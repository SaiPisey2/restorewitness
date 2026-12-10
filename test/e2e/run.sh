#!/usr/bin/env bash
# End-to-end test: restorewitness against kind + Velero + an S3-compatible store.
#
# Deviations from the original plan (all deliberate):
#  - SeaweedFS replaces MinIO (MinIO images are not pullable in the dev environment).
#  - The fixture lives on an emptyDir seeded by `kubectl exec` after the pod starts.
#    local-path PVs are hostPath/local volumes that Velero file-system backup skips,
#    so data that survives the restore proves the backup+restore round trip.
#  - The shop workload is a Deployment, not a StatefulSet, for the same reason.
#  - sweep uses --older-than 1s: the CLI rejects 0s (exit 3), so the test sleeps 2s first.
#  - The egress-blocked check is kept: the sandbox NetworkPolicy is enforced in kind.
#
#  - The egress probe is `nc -z` against the S3 ClusterIP (no DNS ambiguity), with a positive
#    control from the source pod proving the same probe connects outside the sandbox.
#  - The fail drill runs with a 5m timeout: a permanently failing check retries until it.
#
# Env: KIND_CLUSTER (default rw-e2e), FRESH=1 recreate the cluster, KEEP_CLUSTER=1 never delete it.
set -euo pipefail

KIND_CLUSTER="${KIND_CLUSTER:-rw-e2e}"
CTX="kind-${KIND_CLUSTER}"
VELERO_CHART_VERSION="12.2.5"   # Velero 1.18.2; plugin image is pinned in velero-values.yaml
BUSYBOX_IMAGE="busybox:1.37"
S3_IMAGE="chrislusf/seaweedfs:4.57"
SA="system:serviceaccount:restorewitness:restorewitness"

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
E2E="$ROOT/test/e2e"
BIN="$ROOT/bin/restorewitness"
WORK="$(mktemp -d)"
CREATED=0
FAILS=0
TOTAL=0

k() { kubectl --context "$CTX" "$@"; }

pass() { TOTAL=$((TOTAL + 1)); echo "PASS: $1"; }
fail() { TOTAL=$((TOTAL + 1)); FAILS=$((FAILS + 1)); echo "FAIL: $1"; }
check() { # check DESC CMD... : passes when the command succeeds
  local d="$1"; shift
  if "$@" >/dev/null 2>&1; then pass "$d"; else fail "$d"; fi
}
expect_eq() { if [ "$2" = "$3" ]; then pass "$1"; else fail "$1 (got '$2', want '$3')"; fi; }

cleanup() {
  local rc=$?
  if [ "$CREATED" = 1 ] && [ "${KEEP_CLUSTER:-0}" != 1 ]; then
    kind delete cluster --name "$KIND_CLUSTER" >/dev/null 2>&1 || true
  fi
  if [ "$rc" != 0 ] || [ "$FAILS" != 0 ]; then
    for f in "$WORK"/*.stderr "$WORK"/*.out; do
      [ -s "$f" ] && { echo "---- $f"; tail -40 "$f"; }
    done
  fi
  rm -rf "$WORK"
  exit $rc
}
trap cleanup EXIT

for t in kind kubectl helm docker jq; do
  command -v "$t" >/dev/null || { echo "missing tool: $t" >&2; exit 2; }
done

echo "== build"
(cd "$ROOT" && make build >/dev/null)

echo "== cluster"
if [ "${FRESH:-0}" = 1 ]; then kind delete cluster --name "$KIND_CLUSTER" >/dev/null 2>&1 || true; fi
if ! kind get clusters 2>/dev/null | grep -qx "$KIND_CLUSTER"; then
  kind create cluster --name "$KIND_CLUSTER" --wait 120s
  CREATED=1
fi
NODE="${KIND_CLUSTER}-control-plane"
case "$(docker info --format '{{.Architecture}}')" in aarch64|arm64) PLAT=linux/arm64 ;; *) PLAT=linux/amd64 ;; esac
for img in "$BUSYBOX_IMAGE" "$S3_IMAGE"; do
  repo="${img%:*}"; tag="${img##*:}"
  docker exec "$NODE" crictl images 2>/dev/null | awk -v r="$repo" -v t="$tag" '$1 ~ r"$" && $2 == t {f=1} END {exit !f}' && continue
  docker image inspect "$img" >/dev/null 2>&1 || docker pull "$img"
  # single-platform save: `kind load` fails on multi-arch images from the containerd image store
  docker save --platform "$PLAT" "$img" | docker exec --privileged -i "$NODE" ctr -n k8s.io images import - >/dev/null
done

echo "== s3"
k apply -f "$E2E/manifests/s3.yaml" >/dev/null
k -n s3 rollout status deploy/s3 --timeout=180s
sleep 5
bucket=0
for i in 1 2 3 4 5 6; do
  k -n s3 exec deploy/s3 -- sh -c 'echo "s3.bucket.create -name velero" | weed shell -master=localhost:9333' >/dev/null 2>&1 || true
  if k -n s3 exec deploy/s3 -- sh -c 'echo "s3.bucket.list" | weed shell -master=localhost:9333' 2>&1 | grep -q velero; then bucket=1; break; fi
  sleep 5
done
[ "$bucket" = 1 ] || { echo "could not create bucket velero" >&2; exit 1; }

echo "== velero"
helm repo add vmware-tanzu https://vmware-tanzu.github.io/helm-charts >/dev/null 2>&1 || true
helm repo update vmware-tanzu >/dev/null
helm --kube-context "$CTX" upgrade --install velero vmware-tanzu/velero --version "$VELERO_CHART_VERSION" \
  -n velero --create-namespace -f "$E2E/velero-values.yaml" --wait --timeout 5m >/dev/null
for i in $(seq 1 60); do
  [ "$(k -n velero get backupstoragelocation default -o jsonpath='{.status.phase}' 2>/dev/null)" = Available ] && break
  sleep 3
done
expect_eq "velero backup location available" "$(k -n velero get backupstoragelocation default -o jsonpath='{.status.phase}')" Available

echo "== app + backup"
# S3 is emptyDir-backed: after a restart the bucket is empty, so drop stale repo CRs and let Velero re-init.
k -n velero delete backuprepositories.velero.io --all --ignore-not-found >/dev/null
k apply -f "$E2E/manifests/app.yaml" >/dev/null
for i in $(seq 1 60); do
  [ "$(k -n shop get pod -l app=shop-db -o jsonpath='{.items[0].status.phase}' 2>/dev/null)" = Running ] && break
  sleep 2
done
k -n shop exec deploy/shop-db -- sh -c 'seq 1 1000 > /data/rows.txt'
k -n shop wait --for=condition=Ready pod -l app=shop-db --timeout=120s >/dev/null
BACKUP="shop-$(date +%s)"
sed "s/__BACKUP__/$BACKUP/" "$E2E/manifests/backup.yaml" | k apply -f - >/dev/null
phase=""
for i in $(seq 1 120); do
  phase="$(k -n velero get backup "$BACKUP" -o jsonpath='{.status.phase}' 2>/dev/null || true)"
  case "$phase" in Completed|Failed|PartiallyFailed|FailedValidation) break ;; esac
  sleep 3
done
expect_eq "backup $BACKUP completed" "$phase" Completed
[ "$phase" = Completed ] || { echo "cannot continue without a backup"; exit 1; }
pvb="$(k -n velero get podvolumebackups -l "velero.io/backup-name=$BACKUP" -o jsonpath='{.items[*].status.phase}')"
expect_eq "backup has a completed pod volume backup" "$pvb" Completed

S3_IP="$(k -n s3 get svc s3 -o jsonpath='{.spec.clusterIP}')"
for d in pass fail; do sed "s/__BACKUP__/$BACKUP/; s/__S3_IP__/$S3_IP/" "$E2E/drills/$d.yaml" > "$WORK/$d.yaml"; done
# Positive control: the source pod reaches S3, so a blocked probe in the sandbox means the policy works.
expect_eq "(e) control: source pod reaches S3 at $S3_IP:8333" \
  "$(k -n shop exec deploy/shop-db -- sh -c "nc -z -w 3 $S3_IP 8333 >/dev/null 2>&1; echo \$?" | tr -d '[:space:]')" 0

echo "== keys"
FP="$("$BIN" keygen --out "$WORK/rw" | grep -o 'SHA256:[A-Za-z0-9+/]*' | head -1)"
[ -n "$FP" ] || { echo "no fingerprint from keygen"; exit 1; }

UID_BEFORE="$(k get ns shop -o jsonpath='{.metadata.uid}')"
RV_BEFORE="$(k -n shop get deploy shop-db -o jsonpath='{.metadata.resourceVersion}')"

wait_no_sandboxes() {
  for i in $(seq 1 60); do
    [ -z "$(k get ns -l restorewitness.dev/sandbox -o name)" ] && return 0
    sleep 3
  done
  return 1
}
no_rw_restores() { [ -z "$(k -n velero get restores -o name | grep '/rw-' || true)" ]; }

run_drill() { # run_drill NAME OUTDIR [TIMEOUT] -> sets RC, LINE
  set +e
  "$BIN" drill -f "$WORK/$1.yaml" --context "$CTX" --key "$WORK/rw.key" --out "$2" --interval 2s ${3:+--timeout "$3"} >"$WORK/$1.out" 2>"$WORK/$1.stderr"
  RC=$?
  set -e
  LINE="$(tail -1 "$WORK/$1.out")"
  echo "   $LINE"
}
bundle_of() { echo "$1" | sed -n 's/.*bundle=\([^ ]*\).*/\1/p'; }

echo "== pass drill"
run_drill pass "$WORK/runs"
expect_eq "(a) pass drill exits 0" "$RC" 0
PASS_BUNDLE="$(bundle_of "$LINE")"
[ -n "$PASS_BUNDLE" ] && [ -d "$PASS_BUNDLE" ] || { echo "no pass bundle (RC=$RC)" >&2; exit 1; }
check "(a) pass drill prints a bundle directory" test -f "$PASS_BUNDLE/report.json"
check "(a) verify --expect fingerprint succeeds" "$BIN" verify "$PASS_BUNDLE" --expect "$FP"
expect_eq "(a) report verdict PASS" "$(jq -r .verdict "$PASS_BUNDLE/report.json")" PASS
for c in db-ready config-present rows-match egress-blocked; do
  expect_eq "(e) check $c passed" "$(jq -r --arg c "$c" '.checks[] | select(.name==$c) | .status' "$PASS_BUNDLE/report.json")" pass
done
check "(d) sandbox namespaces gone after pass drill" wait_no_sandboxes
check "(d) no rw- restores left after pass drill" no_rw_restores

echo "== fail drill"
run_drill fail "$WORK/runs" 5m
expect_eq "(b) fail drill exits 1" "$RC" 1
FAIL_BUNDLE="$(bundle_of "$LINE")"
[ -n "$FAIL_BUNDLE" ] && [ -d "$FAIL_BUNDLE" ] || { echo "no fail bundle (RC=$RC)" >&2; exit 1; }
expect_eq "(b) report verdict FAIL" "$(jq -r .verdict "$FAIL_BUNDLE/report.json")" FAIL
expect_eq "(b) rows-match is the failing check" "$(jq -r '.checks[] | select(.status=="fail") | .name' "$FAIL_BUNDLE/report.json")" rows-match
check "(d) sandbox namespaces gone after fail drill" wait_no_sandboxes
check "(d) no rw- restores left after fail drill" no_rw_restores

echo "== tamper"
cp -R "$PASS_BUNDLE" "$WORK/tampered"
printf ' ' >> "$WORK/tampered/report.json"
set +e; "$BIN" verify "$WORK/tampered" --expect "$FP" >/dev/null 2>&1; trc=$?; set -e
expect_eq "(c) verify of a tampered report exits 1" "$trc" 1

echo "== source namespace untouched"
expect_eq "(d) shop namespace UID unchanged" "$(k get ns shop -o jsonpath='{.metadata.uid}')" "$UID_BEFORE"
expect_eq "(d) shop-db resourceVersion unchanged" "$(k -n shop get deploy shop-db -o jsonpath='{.metadata.resourceVersion}')" "$RV_BEFORE"

echo "== guard policy"
k apply -f "$ROOT/deploy/namespace.yaml" -f "$ROOT/deploy/rbac.yaml" -f "$ROOT/deploy/guard-policy.yaml" >/dev/null
denied=0
for i in $(seq 1 15); do
  if ! k --as="$SA" create namespace prod-x >/dev/null 2>"$WORK/deny.err"; then denied=1; break; fi
  k delete ns prod-x --wait=false >/dev/null 2>&1 || true
  sleep 2
done
expect_eq "(f) SA creating namespace prod-x is denied" "$denied" 1
check "(f) denial comes from the guard policy" grep -q restorewitness-sandbox-only "$WORK/deny.err"
if cat <<YAML | k --as="$SA" apply -f - >/dev/null 2>&1
apiVersion: v1
kind: Namespace
metadata:
  name: rw-x
  labels: {restorewitness.dev/sandbox: "true"}
YAML
then pass "(f) SA creating labelled rw-x is allowed"; else fail "(f) SA creating labelled rw-x is allowed"; fi
check "(f) SA deleting rw-x is allowed" k --as="$SA" delete namespace rw-x --wait=false
k delete ns prod-x --ignore-not-found --wait=false >/dev/null 2>&1 || true
# Server dry-run still runs admission, so a wrongly allowed request changes nothing.
deny_as_sa() { # deny_as_sa DESC POLICY < manifest
  local d="$1" p="$2" out
  if out="$(k --as="$SA" create --dry-run=server -f - 2>&1)"; then
    fail "$d (allowed)"
  elif echo "$out" | grep -q "$p"; then pass "$d"
  else fail "$d ($(echo "$out" | head -c 200))"; fi
}
deny_as_sa "(f) SA creating an unscoped Restore is denied" restorewitness-restore-sandbox-only <<YAML
apiVersion: velero.io/v1
kind: Restore
metadata:
  name: rw-unscoped
  namespace: velero
  labels: {restorewitness.dev/sandbox: "true", restorewitness.dev/run: abc123}
spec: {backupName: $BACKUP, includeClusterResources: false}
YAML
deny_as_sa "(f) SA creating a NetworkPolicy in shop is denied" restorewitness-netpol-sandbox-only <<YAML
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: rw-probe, namespace: shop}
spec: {podSelector: {}}
YAML

echo "== exec guard"
set +e
k --as="$SA" -n shop exec deploy/shop-db -- true >"$WORK/exec.out" 2>&1; erc=$?
set -e
if [ "$erc" != 0 ] && grep -q restorewitness-exec-sandbox-only "$WORK/exec.out"; then
  pass "(h) SA exec into shop is denied by the exec policy"
else
  fail "(h) SA exec into shop is denied by the exec policy ($(head -c 200 "$WORK/exec.out"))"
fi
k create namespace rw-exec-test >/dev/null
k label namespace rw-exec-test restorewitness.dev/sandbox=true >/dev/null
k -n rw-exec-test run probe --image="$BUSYBOX_IMAGE" --image-pull-policy=IfNotPresent --restart=Never -- sleep 600 >/dev/null
k -n rw-exec-test wait --for=condition=Ready pod/probe --timeout=90s >/dev/null
check "(h) SA exec into a rw- namespace pod is allowed" k --as="$SA" -n rw-exec-test exec probe -- true
k delete ns rw-exec-test --wait=false >/dev/null 2>&1 || true

echo "== service account drill"
# Real SA identity: token-only kubeconfig, so the shipped RBAC and all four policies apply.
k -n restorewitness create token restorewitness --duration=30m > "$WORK/sa.token"
SERVER="$(kubectl config view --raw --minify --context "$CTX" -o jsonpath='{.clusters[0].cluster.server}')"
kubectl config view --raw --minify --context "$CTX" -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | base64 -d > "$WORK/sa-ca.crt"
SAKC="$WORK/sa.kubeconfig"
kubectl config set-cluster sa-kind --kubeconfig "$SAKC" --server "$SERVER" --certificate-authority "$WORK/sa-ca.crt" --embed-certs=true >/dev/null
kubectl config set-credentials restorewitness --kubeconfig "$SAKC" --token "$(cat "$WORK/sa.token")" >/dev/null
kubectl config set-context sa --kubeconfig "$SAKC" --cluster sa-kind --user restorewitness >/dev/null
kubectl config use-context sa --kubeconfig "$SAKC" >/dev/null
expect_eq "(i) kubeconfig identity is the restorewitness SA" \
  "$(kubectl --kubeconfig "$SAKC" auth whoami -o jsonpath='{.status.userInfo.username}' 2>/dev/null)" "$SA"
sa_drill() { # sa_drill NAME OUTDIR -> sets RC, LINE
  set +e
  "$BIN" drill -f "$WORK/$1.yaml" --kubeconfig "$SAKC" --key "$WORK/rw.key" --out "$2" --interval 2s >"$WORK/$1.out" 2>"$WORK/$1.stderr"
  RC=$?
  set -e
  LINE="$(tail -1 "$WORK/$1.out")"
  echo "   $LINE"
}
cp "$WORK/pass.yaml" "$WORK/sa-pass.yaml"
sa_drill sa-pass "$WORK/runs-sa"
expect_eq "(i) SA pass drill exits 0" "$RC" 0
SA_BUNDLE="$(bundle_of "$LINE")"
[ -n "$SA_BUNDLE" ] && [ -d "$SA_BUNDLE" ] || { echo "no SA bundle (RC=$RC)" >&2; exit 1; }
expect_eq "(i) SA report verdict PASS" "$(jq -r .verdict "$SA_BUNDLE/report.json")" PASS
expect_eq "(i) SA drill: every check passed" "$(jq -r '[.checks[] | select(.status!="pass")] | length' "$SA_BUNDLE/report.json")" 0
check "(i) SA bundle verify --expect succeeds" "$BIN" verify "$SA_BUNDLE" --expect "$FP"
check "(i) sandbox namespaces gone after SA drill" wait_no_sandboxes
check "(i) no rw- restores left after SA drill" no_rw_restores
# A drill with another prefix must be stopped by the namespace guard.
sed 's/^  namespaces: \[shop\]$/&\n  sandbox: {prefix: zz-}/' "$WORK/pass.yaml" > "$WORK/sa-zz.yaml"
grep -q 'prefix: zz-' "$WORK/sa-zz.yaml" || { echo "zz drill not generated" >&2; exit 1; }
sa_drill sa-zz "$WORK/runs-sa"
if [ "$RC" != 0 ]; then pass "(i) SA drill with prefix zz- does not succeed (exit $RC)"; else fail "(i) SA drill with prefix zz- does not succeed"; fi
check "(i) zz- denial comes from the namespace guard" grep -q restorewitness-sandbox-only "$WORK/sa-zz.out" "$WORK/sa-zz.stderr"
expect_eq "(i) no zz- namespace left behind" "$(k get ns -o name | grep -c 'namespace/zz-' || true)" 0

echo "== sweep"
cat <<YAML | k apply -f - >/dev/null
apiVersion: v1
kind: Namespace
metadata:
  name: rw-orphan-abc123
  labels: {restorewitness.dev/sandbox: "true", restorewitness.dev/run: abc123}
---
apiVersion: v1
kind: Namespace
metadata:
  name: rw-keepme
YAML
sleep 2
set +e; "$BIN" sweep --context "$CTX" --older-than 1s >"$WORK/sweep.out" 2>"$WORK/sweep.stderr"; src=$?; set -e
expect_eq "(g) sweep exits 0" "$src" 0
for i in $(seq 1 40); do k get ns rw-orphan-abc123 >/dev/null 2>&1 || break; sleep 3; done
check "(g) sweep deleted the orphan sandbox (NotFound)" bash -c "kubectl --context $CTX get ns rw-orphan-abc123 2>&1 | grep -q NotFound"
check "(g) sweep left the unlabelled rw- namespace alone" k get ns rw-keepme
k delete ns rw-keepme --wait=false >/dev/null 2>&1 || true

echo
echo "$((TOTAL - FAILS))/$TOTAL assertions passed"
[ "$FAILS" = 0 ]
