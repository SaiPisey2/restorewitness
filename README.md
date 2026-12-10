# restorewitness

Prove your Velero backups restore. Signed evidence an auditor can verify.

restorewitness restores a Velero backup into a throwaway sandbox namespace, checks that the restored data is really there, measures how long recovery took, and writes a signed evidence bundle. The sandbox is deleted when the drill ends.

## Why

A Velero backup with phase `Completed` does not mean you can restore it. The object store may be missing data, a volume may have been skipped, or the restored app may not start. You only know when you restore and look.

Auditors ask for tested restores. Common references are SOC 2 A1.3, ISO 27001 A.8.13 and DORA Art. 12. restorewitness produces the evidence of a tested restore: what was restored, which checks ran, how long it took, and a signature over all of it. This evidence supports an audit. It does not certify compliance.

## How a drill works

```mermaid
flowchart TD
    A[Resolve backup<br/>by name or latestFrom] --> B[Safety gate<br/>prefix, not a source namespace, does not exist]
    B --> C[Create sandbox namespace<br/>labelled, plus deny-all NetworkPolicy]
    C --> D[Velero Restore<br/>namespaceMapping, excluded resources]
    D --> E[Checks with retry<br/>until all pass or timeout]
    E --> F[Verdict<br/>PASS / FAIL / ERROR]
    F --> G[Cleanup<br/>wait for Restore, delete sandbox and Restore]
    G --> H[Signed bundle + metrics]
```

## Install

With Go:

```sh
go install github.com/SaiPisey2/restorewitness/cmd/restorewitness@v0.2.0
```

Release binaries for linux and darwin on amd64 and arm64 are attached to each GitHub release, with a `SHA256SUMS` file. Each tarball holds the binary, `LICENSE` and `README.md`.

Pull the container image:

```sh
docker pull ghcr.io/saipisey2/restorewitness:v0.2.0
```

Or build it yourself:

```sh
docker build --build-arg VERSION=v0.2.0 -t restorewitness:v0.2.0 .
```

The image is distroless and runs as UID 65532. The `deploy/` manifests expect `ghcr.io/saipisey2/restorewitness:v0.2.0`.

To use it as a kubectl plugin, install the krew manifest: `kubectl krew install --manifest-url https://raw.githubusercontent.com/SaiPisey2/restorewitness/main/plugins/restore-drill.yaml`. Then run `kubectl restore-drill drill ...`. The plugin is not in the krew index yet. Without krew, name the binary `kubectl-restore_drill` and put it on your `PATH`.

## Quickstart

You need a cluster with Velero installed and at least one Completed backup.

Generate a signing key pair. This writes `rw.key` and `rw.pub` and prints the key fingerprint:

```sh
restorewitness keygen
```

```
SHA256:kO0cZc1o0b7mZpN4p0c8kqK3qk0Yq8c6c3m7fG9u0Yw
```

Keep `rw.key` private. Publish the fingerprint somewhere your auditor can read it.

Run a drill. The file below is `examples/postgres-drill.yaml`:

```sh
restorewitness drill -f examples/postgres-drill.yaml --key rw.key --out runs
```

The last line on stdout is the result:

```
PASS orders-postgres rto=1m42.318s backupAge=5h12m9s bundle=runs/orders-postgres-20261210T031502Z-a1b2c3
```

To run several drills, repeat `-f` or pass a directory. A directory contributes its `*.yaml` and `*.yml` files, sorted by name, without recursion.

```sh
restorewitness drill -f drills/ --key rw.key --out runs
```

Every file is validated before the first cluster call. One invalid file exits 3 and runs nothing. Drill names must be unique. Drills run one after another and each prints its own result line. The exit code is the worst one: 2 beats 1 beats 0. After Ctrl-C the drill in progress is cleaned up, the rest print `NOT RUN <drill>`, and the exit code is 2.

Verify the bundle and pin the key:

```sh
restorewitness verify runs/orders-postgres-20261210T031502Z-a1b2c3 \
  --expect SHA256:kO0cZc1o0b7mZpN4p0c8kqK3qk0Yq8c6c3m7fG9u0Yw
```

```
OK SHA256:kO0cZc1o0b7mZpN4p0c8kqK3qk0Yq8c6c3m7fG9u0Yw
```

Use `--dry-run` first to resolve the backup and print the plan without creating anything.

### drill flags

| Flag | Default | Meaning |
|---|---|---|
| `-f`, `--file` | required | Drill file (YAML), or a directory of `.yaml`/`.yml` files. Repeat the flag for several. |
| `--key` | none | ed25519 signing key (PEM PKCS#8). If unset, an ephemeral key is generated and the bundle is self-asserted. |
| `--out` | `runs` | Directory for evidence bundles. |
| `--timeout` | `30m` | Hard limit from restore start. Raised to the RTO objective if lower. |
| `--interval` | `5s` | Retry interval for failing checks. |
| `--allow-partial` | off | Allow PASS when the Restore is `PartiallyFailed`. |
| `--dry-run` | off | Resolve the backup and print the plan. Writes nothing. |
| `--pushgateway` | none | Pushgateway base URL. |
| `--notify-webhook` | none | POST the result as JSON to this URL. Env `RESTOREWITNESS_NOTIFY_WEBHOOK`. |
| `--notify-slack` | none | Post a message to this Slack incoming-webhook URL. Env `RESTOREWITNESS_NOTIFY_SLACK`. |
| `--notify-on` | `fail` | `fail` notifies on FAIL or ERROR, `always` also on PASS. Any other value exits 3. |
| `--kubeconfig`, `--context` | default | Which cluster to use. |

### Scaffold a drill with init

`init` reads the Deployments and StatefulSets in a live namespace and prints a drill file. It only reads from the cluster.

```sh
restorewitness init --namespace orders --schedule nightly -o orders-drill.yaml
```

Pass exactly one of `--backup NAME` or `--schedule NAME`. Without `-o` the file goes to stdout. `-o` refuses to overwrite an existing file (exit 3).

The file has one `podsReady` check per workload, a `resourceExists` check for up to 5 ConfigMaps the pod templates reference, and one `exec` data check. The data check runs `ls -A` on a PVC-backed mount and passes when the directory is not empty. If no workload mounts a PVC or volumeClaimTemplate, the check is a placeholder that prints `replace this check with a real data query` and exits 1, so the drill FAILs until you replace it with a real query. The image needs `sh`. Workloads whose selector has only `matchExpressions` are skipped with a warning. Objectives default to `rto: 15m` and `rpo: 24h`.

## Drill file

```yaml
apiVersion: restorewitness.dev/v1alpha1
kind: Drill
metadata:
  name: orders-postgres
spec:
  velero:
    backup:
      latestFrom:
        includesNamespace: orders
  namespaces: [orders]
  objectives:
    rto: 30m
    rpo: 24h
  checks:
    - name: postgres-ready
      podsReady: {namespace: orders, selector: "app=postgres"}
    - name: orders-table-has-rows
      exec:
        namespace: orders
        selector: "app=postgres"
        container: postgres
        command: ["psql", "-U", "postgres", "-tAc", "select count(*) from orders"]
        expect: {exitCode: 0, stdoutRegex: "^[1-9][0-9]*\\s*$"}
        redact: true
  compliance: ["SOC2:A1.3"]
```

Unknown fields are rejected. A bad file exits with code 3.

| Field | Default | Meaning |
|---|---|---|
| `apiVersion` | required | Must be `restorewitness.dev/v1alpha1`. |
| `kind` | required | Must be `Drill`. |
| `metadata.name` | required | DNS-1123 name, at most 40 characters. |
| `spec.velero.namespace` | `velero` | Namespace where Velero runs. |
| `spec.velero.backup.name` | none | Restore this backup. Set this or `latestFrom`, not both. |
| `spec.velero.backup.latestFrom.schedule` | none | Newest Completed backup of this schedule. |
| `spec.velero.backup.latestFrom.includesNamespace` | none | Newest Completed backup that includes this namespace. Must be listed in `spec.namespaces`. Set exactly one of `schedule` and `includesNamespace`. |
| `spec.namespaces` | required | Source namespaces to restore. Each becomes `<prefix><name>-<runID>`. |
| `spec.sandbox.prefix` | `rw-` | Prefix for sandbox namespaces. Lowercase letters, digits and dashes, ending in `-`. The guard policies in `deploy/` assume `rw-`; change them if you change the prefix. |
| `spec.sandbox.networkPolicy` | `deny-all` | `deny-all` creates a deny-all NetworkPolicy in each sandbox. `none` skips it. |
| `spec.sandbox.keep` | `false` | Keep the sandbox and the Restore after the drill, for debugging. A warning is recorded. |
| `spec.restore.excludedResources` | none | Extra resources to exclude, added to the default list (see the safety model). |
| `spec.objectives.rto` | required | Recovery time objective, for example `30m`. Must be above zero. |
| `spec.objectives.rpo` | required | Recovery point objective, for example `24h`. The age of the backup is compared with it. |
| `spec.checks` | required | One or more checks. Names must be unique. At least one must be a data check, run against the restored pods: an `exec` check, or an `http` check with `expect.bodyRegex`. Otherwise the file is rejected. |
| `spec.compliance` | none | Free-text control tags copied into the report, for example `SOC2:A1.3`. |

Every check namespace must be one of `spec.namespaces`. Use the source name. restorewitness runs the check in the matching sandbox.

### podsReady

Passes when at least `min` pods matching the label selector are Ready.

```yaml
- name: postgres-ready
  podsReady: {namespace: orders, selector: "app=postgres", min: 1}
```

`min` defaults to 1.

### resourceExists

Passes when the named object exists in the sandbox.

```yaml
- name: config-present
  resourceExists: {namespace: stateful-app, apiVersion: v1, kind: ConfigMap, name: app-config}
```

The ServiceAccount needs `get` on that kind. `deploy/rbac.yaml` allows ConfigMaps, PersistentVolumeClaims, Deployments and StatefulSets. Add others as needed.

### exec

Runs a command in a pod that matches the selector and checks the exit code and stdout.

```yaml
- name: orders-table-has-rows
  exec:
    namespace: orders
    selector: "app=postgres"
    container: postgres
    command: ["psql", "-U", "postgres", "-tAc", "select count(*) from orders"]
    expect: {exitCode: 0, stdoutRegex: "^[1-9][0-9]*\\s*$"}
    redact: true
```

`container` is optional. Without it the check uses the container named by the `kubectl.kubernetes.io/default-container` annotation, else the first container, as `kubectl exec` does. The result message names the container that ran the command, for example `exit 0, output matched (container db)`. `expect.exitCode` defaults to 0. `stdoutRegex` is optional. If set, stdout must match it (Go regular expression, unanchored, so add `^` and `$` to anchor it). With `redact: true` the report keeps only the SHA-256 of stdout and drops the stdout and stderr text. Use it when the output is sensitive.

### http

Sends one GET to a Ready pod that matches the selector and checks the status and body. The request goes through an API-server port-forward, so the deny-all NetworkPolicy stays in place and no Service is needed.

```yaml
- name: api-health
  http:
    namespace: orders
    selector: "app=api"
    port: 8080
    path: /healthz
    scheme: http
    expect: {status: 200, bodyRegex: "\"ok\""}
    redact: false
```

`path` defaults to `/` and must not contain `?` or `#` (query strings are not supported). `scheme` defaults to `http` and `expect.status` to 200. `scheme` is `http` or `https`. With `https` the certificate is not verified, because the forwarded address is `127.0.0.1` and never matches it. The request times out after 5 seconds and redirects are not followed. The body is read up to 1 MiB and the report keeps the first 4096 bytes in `stdout`. `bodyRegex` is a Go regular expression, unanchored. It is optional, but an `http` check counts as the drill's data check only when it is set, because a status code alone does not show that data came back. The report records `httpStatus`. With `redact: true` it keeps only the SHA-256 of the body.

No Ready pod, a refused or reset connection, a timeout, or a wrong status or body is a failed attempt, and the check is retried until the drill timeout. A permission denial from the API server, an invalid request, a failure to open the local listening port, or a missing port-forwarder is an ERROR. Like every check, an ERROR result is retried until the drill timeout.

## Verdicts and exit codes

| Verdict | Exit code | Meaning |
|---|---|---|
| PASS | 0 | Restore finished, every check passed, RTO and backup age are within the objectives. |
| FAIL | 1 | The drill ran, but a check failed, the Restore did not finish, or an objective was missed. Reasons are printed to stderr as `reason:` lines and stored in the report. |
| ERROR | 2 | The drill could not run to a verdict, for example no backup was found or the cluster was unreachable. |
| (usage) | 3 | Bad flags or an invalid drill file. |

A `PartiallyFailed` Restore is a FAIL unless you pass `--allow-partial`. A drill with no checks run, or with no measured RTO, never passes.

`verify` uses its own codes: 0 when the bundle is valid, 1 when it does not match, 3 for usage errors.

### RTO and RPO

RTO is the time from Restore creation until the last check, run in order, passed. `measured.rtoSeconds` is null unless every check passed. The drill keeps measuring past the objective, so an overrun is recorded as the real number, not as a cutoff. The verdict is FAIL if RTO is above `objectives.rto`.

RPO is checked against backup age: the time from the backup's completion to the start of the drill. The verdict is FAIL if the backup is older than `objectives.rpo`.

Checks retry every `--interval` until they pass or the timeout is reached. A check that fails for a deterministic reason, such as a wrong row count, is retried until `--timeout` runs out. In CI, set `--timeout` to the longest wait you accept. The default is 30 minutes. If `--timeout` is lower than the RTO objective, it is raised to the RTO.

## Evidence bundle

Each drill writes one directory, `<out>/<drill>-<UTC timestamp>-<runID>/`, with exactly these files:

| File | Content |
|---|---|
| `report.json` | Full result, schema `restorewitness.dev/report/v1`: backup, restore, checks, measured RTO and backup age, verdict, reasons, warnings. |
| `report.md` | The same result for people to read. |
| `junit.xml` | One test case per check, for CI systems. |
| `metrics.prom` | Prometheus text metrics for this run. |
| `manifest.json` | SHA-256 of every other file, the public key and its fingerprint, and the signing time. Schema `restorewitness.dev/manifest/v1`. |
| `manifest.sig` | ed25519 signature over `manifest.json`. |

ERROR runs also write a bundle whenever the drill file is valid. Some fields may be empty. `--dry-run` writes nothing.

### Verifying and pinning keys

`restorewitness verify DIR` checks that every file matches its hash in the manifest, that no files were added or removed, and that the signature is valid for the key in the manifest.

That alone proves the bundle is consistent, not who made it. Anyone can sign a bundle with their own key. To know who made it, pin the key with one of:

- `--expect SHA256:...`: the fingerprint you recorded when you ran `keygen`.
- `--pub rw.pub`: the public key file.

Without pinning, `verify` prints `key is self-asserted; pin it with --expect` on stderr. Bundles from a drill run without `--key` are signed with a one-off key and are always self-asserted.

The fingerprint is `SHA256:` followed by the unpadded base64 of the SHA-256 of the raw 32-byte public key.

## Audit report

`restorewitness report --runs DIR` verifies every bundle under DIR and writes one summary for an auditor.

```sh
restorewitness report --runs ./runs --expect SHA256:... --format html -o report.html
```

| Flag | Meaning |
|---|---|
| `--runs DIR` | Directory of bundles. Required. |
| `--since 2160h` | Only count runs that started in this window. `0` means all. Default 90 days. |
| `--expect FP`, `--pub FILE` | Pin the key, as for `verify`. |
| `--format html\|md\|json` | Default `html`: one file, inline CSS, no scripts and no external requests. |
| `-o FILE` | Write to FILE instead of stdout. An existing file is replaced. |

Per drill it shows runs by verdict, pass rate, last run, RTO min, median and max over PASS runs, the RTO objective, the largest backup age and the longest gap between PASS runs. The pass rate is shown as `pass/runs (percent)`, with the percent floored to one decimal. It never reads 100% unless every run passed, or 0% unless none did. Verdicts other than PASS and FAIL are shown and counted as ERROR.

Each run has an evidence status. `verified` means the bundle checks out and the key is pinned. `unpinned` means it checks out against the key inside it, which proves consistency only. `ephemeral` marks a run signed with a one-off key.

A bundle that fails verification goes in a separate "Invalid evidence" section, listed by directory name with the problems. It is never counted in drill figures and `--since` does not hide it, because its report.json cannot be trusted. Symlinks, unsafe directory names and unreadable directories are skipped and listed under "Skipped entries".

A bundle is also invalid when its directory name does not match the signed report (it must start with `<drill>-` and end with `-<runID>`), or when it repeats the drill and run id of an earlier bundle (the first by directory name is kept). Copies count as invalid evidence.

Exit codes: 0, 1 when a key is pinned and any bundle is invalid, 2 when the report cannot be rendered or written, 3 for usage errors.

## Metrics

`metrics.prom` is written into every bundle. All metrics are gauges with a `drill` label.

| Metric | Labels | Meaning |
|---|---|---|
| `restorewitness_drill_success` | `drill` | 1 if the last drill passed, else 0. |
| `restorewitness_drill_verdict` | `drill`, `verdict` | One series per verdict (PASS, FAIL, ERROR). The current one is 1. |
| `restorewitness_rto_seconds` | `drill` | Measured recovery time. Absent if not measured. |
| `restorewitness_backup_age_seconds` | `drill` | Age of the restored backup. Absent if unknown. |
| `restorewitness_rto_objective_seconds` | `drill` | Configured RTO objective. |
| `restorewitness_rpo_objective_seconds` | `drill` | Configured RPO objective. |
| `restorewitness_checks_failed` | `drill` | Number of checks that failed or errored. |
| `restorewitness_last_run_timestamp_seconds` | `drill` | Unix time the drill finished. |

With `--pushgateway http://pushgateway:9091`, the drill also PUTs these metrics to `/metrics/job/restorewitness/drill/<drill>`. A push failure is recorded as a warning and does not change the verdict. For a node_exporter textfile collector, copy `metrics.prom` into its directory instead.

## Notifications

Pass `--notify-webhook` or `--notify-slack` (or the environment variables in the flag table) to be told when a drill fails. Flags win over the environment. Notifications are sent after the bundle is written and never with `--dry-run`. If the bundle cannot be written, the verdict becomes ERROR with the reason `write bundle: ...`, a notification is still sent with an empty `bundle`, the ERROR verdict is pushed again to the Pushgateway if one is set, and the exit code is 2.

The webhook receives a JSON POST with `drill`, `runID`, `verdict`, `reasons`, `rtoSeconds`, `backupAgeSeconds`, `startedAt`, `finishedAt` and `bundle`. Unmeasured values are `null`. Slack receives `{"text": ...}` with the verdict, RTO, backup age and one line per reason.

Each target has its own 10 second timeout, so a hung webhook does not hold up Slack. Redirects are not followed: a 3xx response is a failed notification. A failed notification is logged as a warning and never changes the verdict or the exit code. The URLs are secrets: they are not written to the report or the logs, only the host is.

## Safety model

A restore drill is a write operation on your cluster, so the tool is built to stay inside one fenced area.

- **Label-gated sandboxes.** Sandbox namespaces are named `<prefix><source>-<runID>` and labelled `restorewitness.dev/sandbox=true`, `restorewitness.dev/run=<runID>` and `restorewitness.dev/drill=<name>`. Cleanup and sweep act only on namespaces that carry these labels.
- **Safety gate.** Before anything is created, every sandbox name must start with the prefix, must differ from every source namespace, and must not already exist. Otherwise the drill stops with an ERROR.
- **Source namespaces are not touched.** The Restore uses `namespaceMapping` into the sandboxes and `includeClusterResources: false`. The only object written outside a sandbox is one labelled Velero `Restore` in the Velero namespace.
- **Excluded resources.** These are never restored into a sandbox, because they could widen network access or act outside the cluster: `networkpolicies.networking.k8s.io`, `ingresses.networking.k8s.io`, `ingresses.extensions`, `services`, `cronjobs.batch`, `jobs.batch`, `httproutes.gateway.networking.k8s.io`, `gateways.gateway.networking.k8s.io`, `certificates.cert-manager.io`, `issuers.cert-manager.io`, `orders.acme.cert-manager.io`, `challenges.acme.cert-manager.io`. Add more with `spec.restore.excludedResources`. Checks use `exec` or a port-forward, which need no Service.
- **Deny-all NetworkPolicy.** Each sandbox gets a `rw-deny-all` policy (ingress and egress) unless you set `networkPolicy: none`. It only works if your CNI enforces NetworkPolicy. The e2e test confirms egress is blocked on kind.
- **Cleanup waits for the Restore.** On exit, including Ctrl-C and SIGTERM, the drill waits up to 3 minutes for a running Restore to finish before it deletes the sandboxes and the Restore. This avoids deleting namespaces while Velero is still writing into them. A second Ctrl-C does not abort cleanup.
- **Sweep.** If the process is killed, run `restorewitness sweep`. It deletes labelled sandbox namespaces and labelled Restores older than `--older-than` (default 6h) in `--velero-namespace` (default `velero`). Use `--dry-run` to list them first. Namespaces that only match the `rw-` prefix but lack the labels are left alone. The CronJob runs sweep in an init container.
- **Guard policies.** `deploy/guard-policy.yaml` has five ValidatingAdmissionPolicies. They apply only to requests from the `restorewitness/restorewitness` ServiceAccount, deny the request (`validationActions: Deny`) and fail closed (`failurePolicy: Fail`). They assume the default `rw-` prefix.
  - `restorewitness-sandbox-only`: namespace create and delete are denied unless the name starts with `rw-` and the namespace carries `restorewitness.dev/sandbox=true`.
  - `restorewitness-exec-sandbox-only`: `pods/exec` is denied unless the namespace starts with `rw-` and carries `restorewitness.dev/sandbox=true`.
  - `restorewitness-portforward-sandbox-only`: `pods/portforward` is denied unless the namespace starts with `rw-` and carries `restorewitness.dev/sandbox=true`.
  - `restorewitness-restore-sandbox-only`: Velero Restore create is denied unless the Restore carries `restorewitness.dev/sandbox=true` and a non-empty `restorewitness.dev/run` label, sets `includeClusterResources: false`, lists `includedNamespaces`, maps every one of them in `namespaceMapping`, and every mapping target starts with `rw-`. It does not check `backupName` or `excludedResources`.
  - `restorewitness-netpol-sandbox-only`: NetworkPolicy create is denied unless the namespace starts with `rw-` and carries `restorewitness.dev/sandbox=true`.

  Restore and NetworkPolicy delete, and reads, are not guarded by a policy; RBAC limits them. The policies need Kubernetes 1.30 or later, where ValidatingAdmissionPolicy is GA.
- **Least-privilege RBAC.** `deploy/rbac.yaml` grants only what the drill uses: get and list on Backups; create, get, list and delete on Restores; get, list, create and delete on namespaces; create and get on NetworkPolicies; get and list on pods; create on `pods/exec` and `pods/portforward`; and `get` on the kinds you check with `resourceExists`. Namespace, exec and port-forward rights are cluster-wide, which is why the guard policies exist. Apply both.

## Run in the cluster

`deploy/` holds a kustomization with a namespace, RBAC, the guard policies and a CronJob that runs nightly at 03:00. The CronJob runs `sweep` in an init container, then `drill`.

Before applying, create three things in the `restorewitness` namespace:

| Object | Name | Content |
|---|---|---|
| ConfigMap | `restorewitness-drill` | One or more `*.yaml` drill files. The job runs `drill -f /config`. |
| Secret | `restorewitness-key` | Key `rw.key`, the private key. |
| PersistentVolumeClaim | `restorewitness-evidence` | Where bundles are written. |

```sh
kubectl create namespace restorewitness
kubectl -n restorewitness create configmap restorewitness-drill --from-file=drill.yaml=examples/postgres-drill.yaml
kubectl -n restorewitness create secret generic restorewitness-key --from-file=rw.key=rw.key
# create the PVC restorewitness-evidence, then:
kubectl apply -k deploy/
```

A failed drill makes the Job fail, so your usual Job-failure alerting works. Add `--pushgateway` to the container args to get metrics too.

## Install with Helm

The chart in `charts/restorewitness` runs the same CronJob, RBAC and guard policies as `deploy/`. Use the chart or `deploy/`, not both. The chart does not create the namespace.

```sh
restorewitness keygen --out rw   # writes rw.key and rw.pub
kubectl -n restorewitness create secret generic restorewitness-key --from-file=rw.key=rw.key
helm install restorewitness charts/restorewitness -n restorewitness \
  --set-file 'drills.shop\.yaml'=examples/stateful-app-drill.yaml
```

The Secret must exist before the first run, with the key file named `rw.key`. Each entry under `drills` becomes a file in a ConfigMap and the job runs `drill -f /config`. Rendering fails if `drills` is empty.

Notification URLs are secrets. Store each in a Secret and set `notify.slackSecret` or `notify.webhookSecret`. Never pass them with `extraArgs`, which ends up in the CronJob spec.

The evidence PVC the chart creates is annotated `helm.sh/resource-policy: keep`, so it and the signed bundles survive `helm uninstall`. Delete it by hand with `kubectl -n restorewitness delete pvc restorewitness-evidence` (the name is the release fullname plus `-evidence`).

| Value | Default | Description |
|---|---|---|
| `drills` | `{}` | File name to drill file content. At least one is required. |
| `schedule` | `0 3 * * *` | CronJob schedule. |
| `image.tag` | `v` + chart `appVersion` | Image tag. |
| `signingKey.secretName` | `restorewitness-key` | Existing Secret with `rw.key`. |
| `evidence.existingClaim` | `""` | Existing PVC. Empty creates one from `evidence.size` and `evidence.storageClass`. |
| `activeDeadlineSeconds` | `3600` | Job deadline. Raise it for many drills. |
| `pushgateway.url` | `""` | Push metrics here. |
| `notify.on` | `fail` | `fail` or `always`. |
| `notify.slackSecret`, `notify.webhookSecret` | unset | Secret `name` and `key` for the notification URLs. |
| `guardPolicies.enabled` | `true` | Render the five guard policies. Disabling removes the sandbox fence; do it only on clusters older than 1.30 with equivalent controls. |

The guard policies match the ServiceAccount `system:serviceaccount:<namespace>:<name>`, where the name is `serviceAccount.name` or the release fullname, so they follow the release name and namespace. All values are in `charts/restorewitness/README.md`.

`deploy/monitoring/` has a PrometheusRule with the alerts `RestoreDrillFailed`, `RestoreDrillStale`, `RestoreDrillRTOExceeded` and `RestoreDrillBackupTooOld` (backup older than the RPO objective), and a Grafana dashboard. Both read the metrics pushed with `pushgateway.url`.

## MCP server

`restorewitness mcp --runs DIR` serves the run history over MCP on stdio. It is read-only. It exposes three tools:

| Tool | Input | Returns |
|---|---|---|
| `list_runs` | none | Runs, newest first, with id, drill, verdict, start time, RTO and backup age. |
| `get_run` | `id` | `verified` (the bundle checks out against the key inside it, not pinned) and `report`, the full report of one run. Trust the report only when `verify_run` with a pinned `expectFingerprint` is ok. |
| `verify_run` | `id`, optional `expectFingerprint` | Whether the bundle verifies, the fingerprint, whether the key was pinned, and any problems. |

The run id is the bundle directory name. Example client configuration:

```json
{
  "mcpServers": {
    "restorewitness": {
      "command": "restorewitness",
      "args": ["mcp", "--runs", "/var/lib/restorewitness/runs"]
    }
  }
}
```

## Testing

```sh
make test   # unit tests
make lint   # go vet and gofmt
make e2e    # end-to-end test on kind
```

`make e2e` needs `kind`, `kubectl`, `helm`, `docker` and `jq`. It creates a kind cluster, installs Velero and an S3-compatible store (SeaweedFS), backs up a small app with a volume, and runs real drills. It asserts that:

- a passing drill exits 0 and its bundle verifies against the key fingerprint;
- a drill with a wrong expectation exits 1 and names the failing check;
- a bundle with a changed file fails `verify` with exit 1;
- sandbox namespaces and `rw-` Restores are gone after both drills, and the source namespace is unchanged (same UID and resourceVersion);
- the restored pod cannot reach the network (deny-all is enforced);
- the guard policies deny the ServiceAccount creating a namespace outside `rw-`, allow labelled `rw-` namespaces, deny exec and port-forward outside `rw-` namespaces, deny a Restore without `namespaceMapping`, and deny a NetworkPolicy in a source namespace;
- a pass drill run with a token-only kubeconfig for the `restorewitness` ServiceAccount succeeds, which proves the shipped RBAC and all five policies allow a legitimate drill, and a drill with `sandbox.prefix: zz-` is denied by the namespace guard;
- `sweep` removes an orphaned labelled sandbox and leaves an unlabelled `rw-` namespace alone;
- an `http` check reads the seeded file from a busybox `httpd` container in the restored pod and records `httpStatus` 200, both as admin and as the ServiceAccount, while `kubectl port-forward` into the source namespace as the ServiceAccount is denied by the port-forward policy;
- a drill with `latestFrom: {schedule: nightly}` restores the Backup labelled `velero.io/schedule-name=nightly`;
- one drill over two namespaces from one backup passes a check in each and removes both sandboxes;
- a drill pushed to a real Pushgateway (reached through a port-forward) exposes all eight `restorewitness_*` metrics with the drill label;
- the file `init` writes for the app namespace parses and carries the placeholder comment, drills to FAIL with the placeholder data check failing, and drills to PASS once the placeholder is replaced with a real query;
- `drill -f pass.yaml -f fail.yaml` and `drill -f DIR` print two verdict lines and exit 1, and a directory with one invalid file exits 3 before any namespace or Restore is created;
- the webhook receives one JSON body for the failing drill and none for the passing one;
- `report --expect` over the runs directory exits 0 with each drill listed and no script, valid JSON with `--format json`, and exit 1 with the copy listed as invalid evidence after a bundle directory is duplicated;
- the Helm chart, installed with an image built from the working tree and loaded into kind, runs a Job created from its CronJob to Succeeded with an `http` check, the bundle copied off the evidence PVC verifies against the key, and the chart's own policies deny its ServiceAccount exec and port-forward in the source namespace.

`make e2e` also needs `python3`, `curl` and `timeout`, and pulls `prom/pushgateway`, `golang` and the distroless base image. It takes about 30 minutes.

Set `KEEP_CLUSTER=1` to keep the cluster, or `FRESH=1` to recreate it.

`make dist VERSION=v0.2.0` builds the release tarballs and `SHA256SUMS` in `dist/`.

## Limitations

- Velero only. Other backup tools are not supported.
- Only Velero file-system backup is exercised by the e2e test. Restores from CSI volume snapshots are untested.
- Four check types: `podsReady`, `resourceExists`, `exec` and `http`. The `http` check sends one GET and cannot set headers or a body. Use `exec` for anything else.
- Velero file-system backup skips `hostPath` and `local` volumes, which includes local-path provisioner volumes. Data on those volumes is not in the backup, so a restore drill cannot prove it.
- Services are not restored, so checks cannot go through a Service. Use `exec` or `http`.
- Checks that need network access will fail under deny-all. Set `networkPolicy: none` only if you accept that.
- One Restore per drill, from one backup. Cluster-scoped resources are not restored.
- The signature proves a bundle was not changed and which key signed it. It does not prove the drill ran honestly on a cluster you do not control. Pin the key and keep it where only the drill job can read it.
- The evidence supports a compliance audit. It does not make you compliant.

## License

Apache-2.0. See `LICENSE`.
