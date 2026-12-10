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
#  - Drills run with a 5m timeout (the RTO objective): a failing or erroring check retries until it.
#  - shop-db has a second container, busybox httpd on :8080 serving the same /data volume, for the
#    http check. Checks that omit `container` therefore run on a two-container pod.
#  - The multi-drill fail drill uses rto 2m and --timeout 2m so the two multi-drill runs stay short.
#  - The Pushgateway and the webhook sink are reached on 127.0.0.1: the Pushgateway through
#    kubectl port-forward, the sink is a small python3 server on the host.
#  - The Helm release is named rw, so its objects (rw-restorewitness*) do not collide with the
#    deploy/ install the ServiceAccount tests use; both stay installed side by side.
#
# Env: KIND_CLUSTER (default rw-e2e), FRESH=1 recreate the cluster, KEEP_CLUSTER=1 never delete it.
set -euo pipefail

KIND_CLUSTER="${KIND_CLUSTER:-rw-e2e}"
CTX="kind-${KIND_CLUSTER}"
VELERO_CHART_VERSION="12.2.5"   # Velero 1.18.2; plugin image is pinned in velero-values.yaml
BUSYBOX_IMAGE="busybox:1.37"
S3_IMAGE="chrislusf/seaweedfs:4.57"
PUSHGW_IMAGE="prom/pushgateway:v1.11.1"
SA="system:serviceaccount:restorewitness:restorewitness"

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
E2E="$ROOT/test/e2e"
BIN="$ROOT/bin/restorewitness"
WORK="$(mktemp -d)"
CREATED=0
BG_PIDS=""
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
  for p in $BG_PIDS; do kill "$p" >/dev/null 2>&1 || true; done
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

for t in kind kubectl helm docker jq python3 curl timeout; do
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
import_image() { # import_image IMAGE [force]
  local img="$1" repo="${1%:*}" tag="${1##*:}"
  if [ -z "${2:-}" ]; then
    docker exec "$NODE" crictl images 2>/dev/null | awk -v r="$repo" -v t="$tag" '$1 ~ r"$" && $2 == t {f=1} END {exit !f}' && return 0
    docker image inspect "$img" >/dev/null 2>&1 || docker pull "$img"
  fi
  # single-platform save: `kind load` fails on multi-arch images from the containerd image store
  docker save --platform "$PLAT" "$img" | docker exec --privileged -i "$NODE" ctr -n k8s.io images import - >/dev/null
}
for img in "$BUSYBOX_IMAGE" "$S3_IMAGE" "$PUSHGW_IMAGE"; do import_image "$img"; done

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

echo "== pushgateway"
k apply -f "$E2E/manifests/pushgateway.yaml" >/dev/null
k -n monitoring rollout status deploy/pushgateway --timeout=120s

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
k apply -f "$E2E/manifests/app.yaml" -f "$E2E/manifests/shop2.yaml" >/dev/null
seed() { # seed NS APP COMMAND: write the fixture once the pod runs, then wait for Ready
  for i in $(seq 1 60); do
    [ "$(k -n "$1" get pod -l app="$2" -o jsonpath='{.items[0].status.phase}' 2>/dev/null)" = Running ] && break
    sleep 2
  done
  k -n "$1" exec "deploy/$2" -c "$3" -- sh -c "$4"
  k -n "$1" wait --for=condition=Ready pod -l app="$2" --timeout=120s >/dev/null
}
seed shop shop-db db 'seq 1 1000 > /data/rows.txt'
seed shop2 shop2-app app 'echo seeded-shop2 > /data/seed.txt'
backup() { # backup NAME NAMESPACES LABELS: create and wait; exits if it does not complete
  local phase=""
  sed "s/__BACKUP__/$1/; s/__NAMESPACES__/$2/; s#__LABELS__#$3#" "$E2E/manifests/backup.yaml" | k apply -f - >/dev/null
  for i in $(seq 1 120); do
    phase="$(k -n velero get backup "$1" -o jsonpath='{.status.phase}' 2>/dev/null || true)"
    case "$phase" in Completed|Failed|PartiallyFailed|FailedValidation) break ;; esac
    sleep 3
  done
  expect_eq "backup $1 completed" "$phase" Completed
  [ "$phase" = Completed ] || { echo "cannot continue without backup $1"; exit 1; }
}
STAMP="$(date +%s)"
BACKUP="shop-$STAMP"
NIGHTLY="nightly-$STAMP"
BOTH="both-$STAMP"
backup "$BACKUP" shop ""
pvb="$(k -n velero get podvolumebackups -l "velero.io/backup-name=$BACKUP" -o jsonpath='{.items[*].status.phase}')"
expect_eq "backup has a completed pod volume backup" "$pvb" Completed
backup "$NIGHTLY" shop "velero.io/schedule-name: nightly"
backup "$BOTH" "shop, shop2" ""
expect_eq "backup $BOTH has a pod volume backup per namespace" \
  "$(k -n velero get podvolumebackups -l "velero.io/backup-name=$BOTH" -o jsonpath='{.items[*].status.phase}')" "Completed Completed"

S3_IP="$(k -n s3 get svc s3 -o jsonpath='{.spec.clusterIP}')"
for d in pass fail latest; do sed "s/__BACKUP__/$BACKUP/; s/__S3_IP__/$S3_IP/" "$E2E/drills/$d.yaml" > "$WORK/$d.yaml"; done
sed "s/__BACKUP__/$BOTH/" "$E2E/drills/two-namespaces.yaml" > "$WORK/both.yaml"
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

run_drill() { # run_drill NAME OUTDIR [TIMEOUT [EXTRA FLAGS...]] -> sets RC, LINE
  local n="$1" o="$2" t="${3:-5m}"
  shift 2; [ $# -gt 0 ] && shift
  set +e
  "$BIN" drill -f "$WORK/$n.yaml" --context "$CTX" --key "$WORK/rw.key" --out "$o" --interval 2s ${t:+--timeout "$t"} "$@" >"$WORK/$n.out" 2>"$WORK/$n.stderr"
  RC=$?
  set -e
  LINE="$(tail -1 "$WORK/$n.out")"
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
expect_eq "(j) http check rows-http passed as admin" "$(jq -r '.checks[] | select(.name=="rows-http") | .status' "$PASS_BUNDLE/report.json")" pass
expect_eq "(j) http check recorded httpStatus 200" "$(jq -r '.checks[] | select(.name=="rows-http") | .httpStatus' "$PASS_BUNDLE/report.json")" 200
check "(j) http body ends with the seeded last row 1000" bash -c "jq -j '.checks[] | select(.name==\"rows-http\") | .stdout' '$PASS_BUNDLE/report.json' | tail -1 | grep -qx 1000"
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

echo "== latestFrom + pushgateway"
k -n monitoring port-forward deploy/pushgateway 19091:9091 >"$WORK/pushgw-pf.log" 2>&1 &
BG_PIDS="$BG_PIDS $!"; disown
for i in $(seq 1 30); do curl -fsS http://127.0.0.1:19091/-/ready >/dev/null 2>&1 && break; sleep 1; done
check "(n) pushgateway reachable through port-forward" curl -fsS http://127.0.0.1:19091/-/ready
run_drill latest "$WORK/runs" 5m --pushgateway http://127.0.0.1:19091
expect_eq "(l) latestFrom drill exits 0" "$RC" 0
LATEST_BUNDLE="$(bundle_of "$LINE")"
expect_eq "(l) latestFrom resolved the nightly backup" "$(jq -r .backup.name "$LATEST_BUNDLE/report.json" 2>/dev/null)" "$NIGHTLY"
expect_eq "(l) latestFrom report verdict PASS" "$(jq -r .verdict "$LATEST_BUNDLE/report.json" 2>/dev/null)" PASS
curl -fsS http://127.0.0.1:19091/metrics > "$WORK/pushgw-metrics.txt" || true
check "(n) push produced no warning" bash -c "! grep -qi pushgateway '$WORK/latest.stderr'"
for m in drill_success drill_verdict rto_seconds backup_age_seconds rto_objective_seconds rpo_objective_seconds checks_failed last_run_timestamp_seconds; do
  check "(n) pushgateway has restorewitness_$m for drill shop-latest" \
    grep -Eq "^restorewitness_$m\{[^}]*drill=\"shop-latest\"" "$WORK/pushgw-metrics.txt"
done
expect_eq "(n) pushed drill_success is 1" \
  "$(grep -E '^restorewitness_drill_success\{[^}]*drill="shop-latest"' "$WORK/pushgw-metrics.txt" | awk '{print $2}')" 1
check "(l) sandbox namespaces gone after latestFrom drill" wait_no_sandboxes

echo "== two namespaces"
run_drill both "$WORK/runs"
expect_eq "(m) two-namespace drill exits 0" "$RC" 0
BOTH_BUNDLE="$(bundle_of "$LINE")"
expect_eq "(m) two-namespace report verdict PASS" "$(jq -r .verdict "$BOTH_BUNDLE/report.json" 2>/dev/null)" PASS
expect_eq "(m) both namespaces got a sandbox" "$(jq -r '.sandboxNamespaces | keys | join(",")' "$BOTH_BUNDLE/report.json" 2>/dev/null)" "shop,shop2"
expect_eq "(m) every check passed in both sandboxes" "$(jq -r '[.checks[] | select(.status=="pass")] | length' "$BOTH_BUNDLE/report.json" 2>/dev/null)" 3
check "(m) both sandboxes gone after the drill" wait_no_sandboxes
check "(m) no rw- restores left after the drill" no_rw_restores

echo "== init"
# init's drill is named shop like the pass drill, so report counts fold them together.
set +e; "$BIN" init --context "$CTX" --namespace shop --backup "$BACKUP" -o "$WORK/init.yaml" >"$WORK/init.out" 2>"$WORK/init.stderr"; irc=$?; set -e
expect_eq "(o) init exits 0" "$irc" 0
check "(o) init file parses (drill --dry-run)" "$BIN" drill -f "$WORK/init.yaml" --context "$CTX" --dry-run
check "(o) init marks the emptyDir fallback as a failing placeholder" \
  grep -q '# replace with a real data query: this placeholder fails on purpose' "$WORK/init.yaml"
# rto 2m only so the failing placeholder stops retrying sooner; the check itself is untouched
sed 's/^    rto: 15m$/    rto: 2m/' "$WORK/init.yaml" > "$WORK/init-raw.yaml"
grep -q "^    rto: 2m$" "$WORK/init-raw.yaml" || { echo "init-raw drill not generated" >&2; exit 1; }
run_drill init-raw "$WORK/runs" 2m
expect_eq "(o) unedited init drill exits 1" "$RC" 1
INIT_BUNDLE="$(bundle_of "$LINE")"
expect_eq "(o) unedited init drill verdict FAIL" "$(jq -r .verdict "$INIT_BUNDLE/report.json" 2>/dev/null)" FAIL
expect_eq "(o) the placeholder data-present is the failing check" \
  "$(jq -r '[.checks[] | select(.status!="pass") | .name] | join(",")' "$INIT_BUNDLE/report.json" 2>/dev/null)" data-present
check "(o) sandbox namespaces gone after unedited init drill" wait_no_sandboxes
check "(o) placeholder replaced with a real query for the fixture" python3 - "$WORK/init.yaml" <<'PY'
import sys
p = sys.argv[1]
s = open(p).read()
old = 'command: ["sh", "-c", "echo \'replace this check with a real data query\' >&2; exit 1"]\n        expect: {exitCode: 0}'
new = 'command: ["sh", "-c", "wc -l < /data/rows.txt"]\n        expect: {exitCode: 0, stdoutRegex: "^\\\\s*1000\\\\s*$"}'
if old not in s:
    sys.exit("placeholder not found")
open(p, "w").write(s.replace(old, new))
PY
run_drill init "$WORK/runs"
expect_eq "(o) edited init drill exits 0" "$RC" 0
INIT_BUNDLE="$(bundle_of "$LINE")"
expect_eq "(o) edited init drill verdict PASS" "$(jq -r .verdict "$INIT_BUNDLE/report.json" 2>/dev/null)" PASS
check "(o) the data-present result names the container db" \
  bash -c "jq -r '.checks[] | select(.name==\"data-present\") | .message' '$INIT_BUNDLE/report.json' | grep -q '(container db)'"
check "(o) sandbox namespaces gone after init drill" wait_no_sandboxes

echo "== multi-drill + notifications"
cat > "$WORK/sink.py" <<'PY'
import http.server, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        with open(sys.argv[2], "ab") as f:
            f.write(body.replace(b"\n", b" ") + b"\n")
        self.send_response(204)
        self.end_headers()
    def log_message(self, *a):
        pass
s = http.server.HTTPServer(("127.0.0.1", 0), H)
open(sys.argv[1], "w").write(str(s.server_address[1]))
s.serve_forever()
PY
: > "$WORK/hooks.jsonl"
python3 "$WORK/sink.py" "$WORK/sink.port" "$WORK/hooks.jsonl" >/dev/null 2>&1 &
BG_PIDS="$BG_PIDS $!"; disown
for i in $(seq 1 20); do [ -s "$WORK/sink.port" ] && break; sleep 0.5; done
SINK="http://127.0.0.1:$(cat "$WORK/sink.port")/hook"
mkdir -p "$WORK/multi" "$WORK/multi-bad"
cp "$WORK/pass.yaml" "$WORK/multi/a-pass.yaml"
sed 's/^metadata: {name: shop}$/metadata: {name: shop-broken}/; s/rto: 5m/rto: 2m/' "$WORK/fail.yaml" > "$WORK/multi/b-fail.yaml"
grep -q 'name: shop-broken' "$WORK/multi/b-fail.yaml" || { echo "multi fail drill not generated" >&2; exit 1; }
multi() { # multi OUTNAME ARGS... -> sets RC
  set +e
  "$BIN" drill "$@" --context "$CTX" --key "$WORK/rw.key" --out "$WORK/runs" --interval 2s --timeout 2m >"$WORK/$MOUT.out" 2>"$WORK/$MOUT.stderr"
  RC=$?
  set -e
  sed 's/^/   /' "$WORK/$MOUT.out"
}
verdicts() { grep -cE '^(PASS|FAIL|ERROR) ' "$WORK/$1.out" || true; }
MOUT=multi-files multi -f "$WORK/multi/a-pass.yaml" -f "$WORK/multi/b-fail.yaml" --notify-webhook "$SINK"
expect_eq "(p) drill -f pass -f fail exits 1" "$RC" 1
expect_eq "(p) drill -f pass -f fail prints two verdict lines" "$(verdicts multi-files)" 2
check "(p) the pass drill line is PASS shop" grep -q '^PASS shop ' "$WORK/multi-files.out"
check "(p) the fail drill line is FAIL shop-broken" grep -q '^FAIL shop-broken ' "$WORK/multi-files.out"
expect_eq "(r) webhook received exactly one notification" "$(grep -c . "$WORK/hooks.jsonl" || true)" 1
expect_eq "(r) webhook body is the FAIL drill" "$(jq -r '"\(.drill) \(.verdict)"' "$WORK/hooks.jsonl" 2>/dev/null | head -1)" "shop-broken FAIL"
expect_eq "(r) no notification for the PASS drill" "$(jq -r 'select(.drill=="shop") | .drill' "$WORK/hooks.jsonl" 2>/dev/null | grep -c . || true)" 0
check "(r) webhook body names its bundle and run id" bash -c "jq -e '(.bundle | length > 0) and (.runID | length > 0)' '$WORK/hooks.jsonl'"
MOUT=multi-dir multi -f "$WORK/multi"
expect_eq "(p) drill -f DIR exits 1" "$RC" 1
expect_eq "(p) drill -f DIR prints two verdict lines" "$(verdicts multi-dir)" 2
check "(p) drill -f DIR ran both drills" bash -c "grep -q '^PASS shop ' '$WORK/multi-dir.out' && grep -q '^FAIL shop-broken ' '$WORK/multi-dir.out'"
check "(p) sandbox namespaces gone after multi-drill" wait_no_sandboxes
cp "$WORK/pass.yaml" "$WORK/multi-bad/a-pass.yaml"
printf 'apiVersion: restorewitness.dev/v1alpha1\nkind: Drill\nmetadata: {name: bad}\nspec: {bogus: 1}\n' > "$WORK/multi-bad/b-bad.yaml"
NS_BEFORE="$(k get ns -o name | sort | tr '\n' ' ')"
MOUT=multi-bad multi -f "$WORK/multi-bad"
expect_eq "(p) drill -f DIR with an invalid file exits 3" "$RC" 3
expect_eq "(p) the invalid directory printed no verdict" "$(verdicts multi-bad)" 0
expect_eq "(p) the invalid directory created no namespace" "$(k get ns -o name | sort | tr '\n' ' ')" "$NS_BEFORE"
check "(p) the invalid directory created no restore" no_rw_restores

echo "== report"
set +e; "$BIN" report --runs "$WORK/runs" --expect "$FP" --format html -o "$WORK/report.html" >"$WORK/report.out" 2>"$WORK/report.stderr"; rrc=$?; set -e
expect_eq "(q) report --format html exits 0" "$rrc" 0
for d in shop shop-broken shop-latest shop-both; do
  check "(q) html report lists drill $d" grep -q ">$d<" "$WORK/report.html"
done
check "(q) html report has no <script" bash -c "! grep -qi '<script' '$WORK/report.html'"
set +e; "$BIN" report --runs "$WORK/runs" --expect "$FP" --format json -o "$WORK/report.json" >/dev/null 2>&1; jrc=$?; set -e
expect_eq "(q) report --format json exits 0" "$jrc" 0
expect_eq "(q) json report parses and has 4 drills, none invalid" \
  "$(jq -r '"\(.drills | length) \(.invalidTotal)"' "$WORK/report.json" 2>/dev/null)" "4 0"
cp -R "$WORK/runs" "$WORK/runs-dup"
DUP="shop-29991231T235959Z-$(jq -r .runID "$PASS_BUNDLE/report.json")"
cp -R "$PASS_BUNDLE" "$WORK/runs-dup/$DUP"
set +e; "$BIN" report --runs "$WORK/runs-dup" --expect "$FP" --format html -o "$WORK/report-dup.html" >/dev/null 2>"$WORK/report-dup.stderr"; drc=$?; set -e
expect_eq "(q) report with a duplicated bundle exits 1" "$drc" 1
check "(q) the copy is listed under Invalid evidence" bash -c "grep -q 'Invalid evidence' '$WORK/report-dup.html' && grep -q '$DUP' '$WORK/report-dup.html'"
"$BIN" report --runs "$WORK/runs-dup" --expect "$FP" --format json -o "$WORK/report-dup.json" >/dev/null 2>&1 || true
expect_eq "(q) json lists only the copy as invalid" "$(jq -r '[.invalid[].id] | join(",")' "$WORK/report-dup.json" 2>/dev/null)" "$DUP"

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

echo "== port-forward guard"
# timeout: a wrongly allowed forward would otherwise run until killed
set +e
timeout 30 kubectl --context "$CTX" --as="$SA" -n shop port-forward deploy/shop-db 18080:8080 >"$WORK/pf-deny.out" 2>&1; prc=$?
set -e
if [ "$prc" != 0 ] && [ "$prc" != 124 ] && grep -q restorewitness-portforward-sandbox-only "$WORK/pf-deny.out"; then
  pass "(k) SA port-forward into shop is denied by the portforward policy"
else
  fail "(k) SA port-forward into shop is denied by the portforward policy (exit $prc: $(head -c 300 "$WORK/pf-deny.out"))"
fi

echo "== service account drill"
# Real SA identity: token-only kubeconfig, so the shipped RBAC and all five policies apply.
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
  "$BIN" drill -f "$WORK/$1.yaml" --kubeconfig "$SAKC" --key "$WORK/rw.key" --out "$2" --interval 2s --timeout 5m >"$WORK/$1.out" 2>"$WORK/$1.stderr"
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
expect_eq "(k) SA drill http check passed through the sandbox port-forward" \
  "$(jq -r '.checks[] | select(.name=="rows-http") | "\(.status) \(.httpStatus)"' "$SA_BUNDLE/report.json")" "pass 200"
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

echo "== helm chart"
# Release rw: objects are rw-restorewitness*, so the deploy/ install above can stay.
CHART_SA="system:serviceaccount:restorewitness:rw-restorewitness"
if docker build --build-arg VERSION=e2e -t restorewitness:e2e "$ROOT" >"$WORK/docker-build.out" 2>&1; then
  pass "(s) image builds from HEAD"
else
  fail "(s) image builds from HEAD"; exit 1
fi
import_image restorewitness:e2e force
k -n restorewitness create secret generic restorewitness-key --from-file=rw.key="$WORK/rw.key" \
  --dry-run=client -o yaml | k apply -f - >/dev/null
k -n restorewitness delete job e2e-run --ignore-not-found --wait=true >/dev/null
k -n restorewitness delete pod evidence-reader --ignore-not-found --wait=true >/dev/null
check "(s) helm install succeeds" helm --kube-context "$CTX" upgrade --install rw "$ROOT/charts/restorewitness" -n restorewitness \
  --set image.repository=restorewitness --set image.tag=e2e --set image.pullPolicy=Never --set timeout=5m \
  --set-file 'drills.shop\.yaml'="$WORK/pass.yaml"
expect_eq "(s) chart renders the drill into its ConfigMap" \
  "$(k -n restorewitness get configmap rw-restorewitness-drill -o jsonpath='{.data.shop\.yaml}' | grep -c 'name: rows-http')" 1
k -n restorewitness create job --from=cronjob/rw-restorewitness e2e-run >/dev/null
jstate=""
for i in $(seq 1 200); do
  [ "$(k -n restorewitness get job e2e-run -o jsonpath='{.status.succeeded}')" = 1 ] && { jstate=Succeeded; break; }
  [ "$(k -n restorewitness get job e2e-run -o jsonpath='{.status.failed}')" = 1 ] && { jstate=Failed; break; }
  sleep 3
done
k -n restorewitness logs job/e2e-run --all-containers >"$WORK/job.out" 2>&1 || true
expect_eq "(s) job from the CronJob succeeded" "$jstate" Succeeded
[ "$jstate" = Succeeded ] || k -n restorewitness describe job e2e-run >"$WORK/job-describe.out" 2>&1 || true
check "(s) job printed PASS shop" grep -q '^PASS shop ' "$WORK/job.out"
CHART_DIR="$(sed -n 's/^PASS shop .*bundle=\/evidence\/\([^ ]*\).*/\1/p' "$WORK/job.out" | tail -1)"
sed "s/__CLAIM__/rw-restorewitness-evidence/" "$E2E/manifests/evidence-reader.yaml" | k apply -f - >/dev/null
k -n restorewitness wait --for=condition=Ready pod/evidence-reader --timeout=90s >/dev/null || true
if [ -n "$CHART_DIR" ] && k -n restorewitness cp "evidence-reader:/evidence/$CHART_DIR" "$WORK/chart-bundle" >"$WORK/kcp.out" 2>&1; then
  pass "(s) bundle copied off the evidence PVC"
else
  fail "(s) bundle copied off the evidence PVC (dir '$CHART_DIR')"
fi
check "(s) chart bundle verify --expect succeeds" "$BIN" verify "$WORK/chart-bundle" --expect "$FP"
expect_eq "(s) chart bundle verdict PASS" "$(jq -r .verdict "$WORK/chart-bundle/report.json" 2>/dev/null)" PASS
expect_eq "(s) chart drill http check passed" \
  "$(jq -r '.checks[] | select(.name=="rows-http") | "\(.status) \(.httpStatus)"' "$WORK/chart-bundle/report.json" 2>/dev/null)" "pass 200"
expect_eq "(s) chart bundle records toolVersion e2e" "$(jq -r .toolVersion "$WORK/chart-bundle/report.json" 2>/dev/null)" e2e
check "(s) sandbox namespaces gone after the chart job" wait_no_sandboxes
# The chart policies must bind to the chart ServiceAccount, not to the deploy/ one.
set +e
k --as="$CHART_SA" -n shop exec deploy/shop-db -c db -- true >"$WORK/chart-exec.out" 2>&1; crc=$?
set -e
if [ "$crc" != 0 ] && grep -q rw-restorewitness-exec-sandbox-only "$WORK/chart-exec.out"; then
  pass "(s) chart SA exec into shop is denied by the chart exec policy"
else
  fail "(s) chart SA exec into shop is denied by the chart exec policy ($(head -c 200 "$WORK/chart-exec.out"))"
fi
set +e
timeout 30 kubectl --context "$CTX" --as="$CHART_SA" -n shop port-forward deploy/shop-db 18081:8080 >"$WORK/chart-pf.out" 2>&1; crc=$?
set -e
if [ "$crc" != 0 ] && [ "$crc" != 124 ] && grep -q rw-restorewitness-portforward-sandbox-only "$WORK/chart-pf.out"; then
  pass "(s) chart SA port-forward into shop is denied by the chart portforward policy"
else
  fail "(s) chart SA port-forward into shop is denied by the chart portforward policy (exit $crc: $(head -c 200 "$WORK/chart-pf.out"))"
fi

echo
echo "$((TOTAL - FAILS))/$TOTAL assertions passed"
[ "$FAILS" = 0 ]
