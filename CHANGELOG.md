# Changelog

All notable changes to this project are documented here.
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses [Semantic Versioning](https://semver.org/).

## [0.2.0] - 2026-12-10

### Added
- An `http` check. It port-forwards to the first Ready pod that matches the selector, sends one GET (5 second timeout, redirects not followed) and checks the status and an optional body regex. The report records `httpStatus`, and `redact: true` keeps only the body SHA-256. A `path` with `?` or `#` is rejected, because query strings are not supported. No Ready pod, a refused or reset connection and a timeout are failed attempts; a permission denial, an invalid request, a failure to open the local port and a missing port-forwarder are errors. The port-forward dial is bounded.
- `pods/portforward` create in `deploy/rbac.yaml`, and a `restorewitness-portforward-sandbox-only` guard policy that limits port-forward to labelled `rw-` namespaces.
- Gauges `restorewitness_rto_objective_seconds` and `restorewitness_rpo_objective_seconds` in `metrics.prom` and the Pushgateway push.
- `drill --notify-webhook`, `--notify-slack` and `--notify-on fail|always`, with env fallbacks `RESTOREWITNESS_NOTIFY_WEBHOOK` and `RESTOREWITNESS_NOTIFY_SLACK`. Never sent with `--dry-run`. Each target has its own 10 second timeout and redirects are not followed. Failures are warnings and only the URL host is logged. A failure to write the bundle is an ERROR: it is still notified, with an empty `bundle`, and the ERROR verdict is pushed again to the Pushgateway.
- `init`, which scaffolds a drill file from a namespace: one `podsReady` per Deployment and StatefulSet, `resourceExists` for up to 5 referenced ConfigMaps, and an `exec` data check on a workload that mounts a PVC. Without such a workload the data check is a placeholder that fails until it is replaced with a real query. It only reads from the cluster, refuses to overwrite `-o FILE`, and removes a partly written file.
- `drill -f` can be repeated and can name a directory. All drills are validated first, run in sequence and exit with the worst code. After an interrupt the drills not started print `NOT RUN <drill>` and the exit code is 2.
- `report`, which verifies a directory of evidence bundles and writes an HTML, Markdown or JSON summary for an auditor: pass rate, RTO statistics and longest gap between passes per drill. Bundles that fail verification, including copies of an earlier bundle and bundles whose directory name does not match the signed report, are listed apart by directory name and never counted. Runs signed with an ephemeral key are marked `ephemeral`. Exit 1 when a key is pinned and a bundle is invalid.
- A Helm chart, `charts/restorewitness`, with the CronJob, RBAC, evidence PVC and the five guard policies. The policies match the release ServiceAccount, so a non-default release name or namespace works. The evidence PVC is kept on `helm uninstall`.
- `deploy/monitoring/` with a PrometheusRule (`RestoreDrillFailed`, `RestoreDrillStale`, `RestoreDrillRTOExceeded`, `RestoreDrillBackupTooOld`) and a Grafana dashboard.
- The e2e test now covers the `http` check (as admin and as the ServiceAccount, with port-forward into a source namespace denied), `latestFrom.schedule`, a two-namespace drill, a real Pushgateway, an `init` file that FAILs until its placeholder is replaced and then PASSes, multi-drill exit codes, webhook notifications, `report` with a duplicated bundle, and the Helm chart running a Job from its CronJob with an image built from the tree and a bundle verified off the evidence PVC.

### Changed
- A drill now needs at least one data check: an `exec` check, or an `http` check with `expect.bodyRegex`.
- The `exec` result message names the container that ran the command, for example `exit 0, output matched (container db)`.
- `deploy/cronjob.yaml` runs `drill -f /config` with the ConfigMap mounted as a directory, and uses image `v0.2.0`.

### Fixed
- An `exec` check without `container` on a pod with more than one container was an ERROR, because the API server requires a container name. It now uses the `kubectl.kubernetes.io/default-container` annotation or the first container, like `kubectl exec`.

## [0.1.1] - 2026-12-10

### Added
- Help and usage text show `kubectl restore-drill` when the binary runs as a kubectl plugin.
- A krew manifest, `plugins/restore-drill.yaml`, so the tool installs as `kubectl restore-drill`.
- An e2e drill that runs as the `restorewitness` ServiceAccount, using a token-only kubeconfig, to prove the shipped RBAC and guard policies allow a legitimate drill, and that a drill with a `zz-` prefix is denied.
- A GitHub Actions workflow, `image.yml`, that builds a multi-arch (amd64 and arm64) container image on `v*` tags, or by manual dispatch, and pushes it to `ghcr.io/saipisey2/restorewitness` as the version tag and `latest`.

## [0.1.0] - 2026-12-10

First release.

### Added
- `restorewitness drill`: restores a Velero backup into labelled `rw-` sandbox namespaces, runs checks with retry, measures RTO and backup age, and returns a PASS, FAIL or ERROR verdict.
- Backup selection by name, or the latest Completed backup of a schedule or of a namespace (`latestFrom`).
- Three check types: `podsReady`, `resourceExists` and `exec`, with optional output redaction for `exec`.
- Signed evidence bundle: `report.json`, `report.md`, `junit.xml`, `metrics.prom`, `manifest.json` and `manifest.sig`, signed with ed25519.
- `restorewitness keygen` and `restorewitness verify` with key pinning by `--expect` fingerprint or `--pub` file.
- Prometheus textfile metrics and optional push to a Pushgateway (`--pushgateway`).
- Safety model: sandbox gate, deny-all NetworkPolicy, default excluded resource list, cleanup that waits for the Restore to finish, and `restorewitness sweep` for leftovers from crashed runs.
- `restorewitness mcp`: read-only MCP server over a run history directory with `list_runs`, `get_run` and `verify_run`.
- Deploy manifests in `deploy/`: namespace, least-privilege RBAC, a nightly CronJob, and four ValidatingAdmissionPolicies for the ServiceAccount. They deny namespace create and delete, `pods/exec` and NetworkPolicy create outside `rw-` namespaces labelled `restorewitness.dev/sandbox=true`, and deny Restore create unless it is labelled, excludes cluster resources and maps every included namespace to an `rw-` namespace.
- A drill must have at least one `exec` check; a drill with only `podsReady` or `resourceExists` checks is rejected with exit code 3.
- Container image (distroless, non-root), `make dist` release packaging and a krew manifest template.
- End-to-end test on kind with Velero and an S3-compatible store (`make e2e`).

[0.1.0]: https://github.com/SaiPisey2/restorewitness/releases/tag/v0.1.0
