# restorewitness chart

Runs scheduled Velero restore drills as a CronJob. Each run restores into labelled `rw-` sandbox namespaces, runs the checks and writes signed evidence to a volume. The chart renders the same RBAC and the same five guard policies as `deploy/`. Install the chart or `deploy/`, not both.

The chart does not create the namespace. Install into an existing one with `helm install -n NS`.

## Install

1. Create a signing key and store it as a Secret in the release namespace. The key file name must be `rw.key`.

   ```sh
   restorewitness keygen --out rw   # writes rw.key and rw.pub
   kubectl -n restorewitness create secret generic restorewitness-key --from-file=rw.key=rw.key
   ```

2. Install with at least one drill file. `helm template` fails with `set .Values.drills: at least one drill file is required` if there is none.

   ```sh
   helm install restorewitness charts/restorewitness -n restorewitness \
     --set-file 'drills.shop\.yaml'=examples/stateful-app-drill.yaml
   ```

   Escape the dot in the file name (`shop\.yaml`). Every key under `drills` becomes a file in the ConfigMap, mounted at `/config` and run with `drill -f /config`.

## Guard policies and the ServiceAccount name

The policies match the request username `system:serviceaccount:<release namespace>:<service account name>`. The service account name is `serviceAccount.name`, or the release fullname. With release `nightly` in namespace `backups` that is `system:serviceaccount:backups:nightly-restorewitness`. Policy, ClusterRole and binding names are prefixed with the release fullname.

## Values

| Value | Default | Description |
|---|---|---|
| `drills` | `{}` | Map of file name to drill file content. At least one is required. |
| `image.repository` | `ghcr.io/saipisey2/restorewitness` | Image repository. |
| `image.tag` | `""` | Image tag. Empty uses `v` plus the chart `appVersion`. |
| `image.pullPolicy` | `IfNotPresent` | Image pull policy. |
| `schedule` | `0 3 * * *` | CronJob schedule. |
| `timeout` | `""` | Passed as `--timeout`. Empty uses the binary default (30m). |
| `activeDeadlineSeconds` | `3600` | Job deadline. Raise it for many drills: drills run one after another and the Job is killed at this limit. |
| `serviceAccount.name` | `""` | ServiceAccount name. Empty uses the release fullname. |
| `signingKey.secretName` | `restorewitness-key` | Existing Secret with the private key under `rw.key`. |
| `evidence.existingClaim` | `""` | Use this PVC for evidence. Empty creates one, named `<release fullname>-evidence`. |
| `evidence.size` | `1Gi` | Size of the created PVC. |
| `evidence.storageClass` | `""` | Storage class of the created PVC. Empty uses the cluster default. |
| `pushgateway.url` | `""` | Pushgateway base URL, passed as `--pushgateway`. |
| `notify.on` | `fail` | `fail` or `always`, passed as `--notify-on`. |
| `notify.slackSecret.name` / `.key` | `""` / `url` | Secret holding a Slack incoming-webhook URL, exposed as `RESTOREWITNESS_NOTIFY_SLACK`. Unset when name is empty. |
| `notify.webhookSecret.name` / `.key` | `""` / `url` | Secret holding a webhook URL, exposed as `RESTOREWITNESS_NOTIFY_WEBHOOK`. Unset when name is empty. |
| `extraArgs` | `[]` | Extra arguments appended to `drill`. Never put notification URLs here: they are secrets and would show in the CronJob spec. Use `notify.slackSecret` and `notify.webhookSecret`. |
| `resources` | requests 50m CPU, 64Mi; limit 256Mi | Resources of the drill container. |
| `guardPolicies.enabled` | `true` | Render the five ValidatingAdmissionPolicies and bindings. They need Kubernetes 1.30 or later. Disabling them removes the sandbox fence: the ServiceAccount can then create and delete any namespace and exec or port-forward into any pod its RBAC allows. Disable only on clusters older than 1.30 that have equivalent controls. |
| `nameOverride` | `""` | Override the chart name. |
| `fullnameOverride` | `""` | Override the release fullname used for object names. |

Notification URLs are secrets. Put them in a Secret and set `notify.slackSecret` or `notify.webhookSecret`; never pass them with `extraArgs`.

## Evidence volume

The created evidence PVC has the annotation `helm.sh/resource-policy: keep`, so `helm uninstall` leaves it and the signed bundles in place. Delete it by hand when you no longer need the evidence:

```sh
kubectl -n restorewitness delete pvc restorewitness-evidence   # <release fullname>-evidence
```

## Pod security

The pod runs as UID 65532 with a read-only root filesystem, all capabilities dropped and the RuntimeDefault seccomp profile. `/tmp` is an emptyDir. A `sweep` init container removes sandboxes older than 6 hours before each run.

## Monitoring

`deploy/monitoring/` has a PrometheusRule with the alerts `RestoreDrillFailed`, `RestoreDrillStale`, `RestoreDrillRTOExceeded` and `RestoreDrillBackupTooOld`, and a Grafana dashboard. Set `pushgateway.url` so the drill pushes its metrics.
