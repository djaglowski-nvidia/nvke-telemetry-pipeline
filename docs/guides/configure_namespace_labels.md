# Configure namespace labels

NKTP does not create or own its release namespace. The namespace must have
`pod-security.kubernetes.io/enforce: privileged` before NKTP workloads start,
because the node Collector and node-exporter use host paths and namespaces.

A pre-install and pre-upgrade Job checks this label before workloads start.
When the value is already correct, kubectl sends an empty merge patch, preserving
the original field manager. A missing label is added as `privileged` with field
manager `nktp-namespace-labeling`. A different value fails the hook and blocks
installation or upgrade without changing the label. Update the platform's
namespace policy explicitly before retrying, including its source of truth if
it is managed by GitOps.
Remove any previous `namespace.labeling.enabled` setting from your overrides;
this switch is no longer supported.
Helm can retain this removed key in stored release values when upgrading with
`--reuse-values` or without supplying new values, causing schema validation to
fail. Use `--reset-values` and resupply all custom settings you want to keep,
as shown in [Upgrade the chart](../../nktp/README.md#upgrade-the-chart).

## Install with Helm

Run checkout commands from the repository root after reviewing the chart's
[prerequisites](../../nktp/README.md#prerequisites) and
[building dependencies](../../nktp/README.md#install). Use your intended
cluster's kubeconfig, edit the release, namespace and overrides-file path below,
then install:

```bash
NKTP_RELEASE=nktp
NKTP_NAMESPACE=nktp
NKTP_VALUES_FILE=/path/to/my-values.yaml
helm install "$NKTP_RELEASE" ./nktp --namespace "$NKTP_NAMESPACE" \
  --create-namespace --values "$NKTP_VALUES_FILE" --wait
```

Helm creates the namespace before storing its release, then runs the labeling
Job before NKTP workloads. The same idempotent Job runs before upgrades and can
start under `restricted` Pod Security enforcement. It only gets permission to
read and patch the release namespace; it does not change namespace ownership.
`task install` already passes `--create-namespace`.

The installer must be allowed to create and delete the hook Job, ServiceAccount,
ClusterRole and ClusterRoleBinding, and grant `get`/`patch` access to the release
namespace. Helm deletes hook resources before recreating them and deletes
successful Jobs.
Override `namespace.labeling.image` to choose a kubectl image, or
`global.imageRegistry` to use a mirror. Set `namespace.labeling.resources` to
adjust the Job's requests and limits.

## Scheduling and private registries

The mandatory hook defaults to `tolerations: [{operator: Exists}]` so it can
run on fully tainted clusters, including nodes with `NoExecute` taints.
Replace `namespace.labeling.tolerations` with a narrower list if needed; an
empty list uses Kubernetes' default tolerations.

The hook Pod uses `global.imagePullSecrets`. For example, add these values to
your overrides file, replacing the taint key and existing Secret name:

```yaml
namespace:
  labeling:
    tolerations:
      - key: dedicated
        operator: Equal
        value: telemetry
        effect: NoSchedule
global:
  imagePullSecrets:
    - name: registry-credentials
```

Registry Secrets must exist in the release namespace before the pre-install
or pre-upgrade hook runs. Provision the namespace and Secrets through platform
automation before installing; a Secret created as an ordinary chart resource
is unavailable to the pre-install hook. When using a private registry, also set
`global.imageRegistry` or `namespace.labeling.image` to its image location.

## Deployment integrations

For Argo CD, use `CreateNamespace=true` or platform automation to create the
destination namespace first. Argo CD
[maps the Helm hooks to PreSync](https://argo-cd.readthedocs.io/en/stable/user-guide/helm/#helm-hooks).
For Kustomize, kapp and other render-and-apply tools, arrange for the hook's
ServiceAccount and RBAC to exist before the Job, and wait for the Job before
applying workloads.

## Uninstall and cleanup

Uninstalling NKTP leaves the namespace and its label
unchanged. Successful hook Jobs are deleted automatically. The helper
ServiceAccount and RBAC remain between runs; the next install or
upgrade recreates them. After uninstalling, you can remove these helpers
separately using the release and namespace settings above:

```bash
kubectl delete job,serviceaccount,clusterrole,clusterrolebinding \
  --namespace "$NKTP_NAMESPACE" --ignore-not-found \
  --selector "app.kubernetes.io/name=nktp-namespace-labeling,app.kubernetes.io/instance=$NKTP_RELEASE,nktp.nvidia.io/release-namespace=$NKTP_NAMESPACE"
```
