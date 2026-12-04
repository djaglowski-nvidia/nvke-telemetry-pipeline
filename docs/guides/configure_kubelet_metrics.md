# Configure kubelet metrics

Each DaemonSet collector scrapes the kubelet on its own node over HTTPS every
30 seconds. The collector connects directly to the node's host IP on port 10250.
These scrapes do not use a ServiceMonitor or the Target Allocator. The collector
authenticates with its projected service-account token and has read-only
`nodes/metrics` permission.

The scrapes come from the `kubelet_metrics` blueprint, declared as
`receivers.blueprint/kubelet_metrics` in `daemonset.otelcol.config`. Its `jobs`
parameter maps each scrape job's name to a kubelet metrics path. By default
there are three jobs:

- `kubelet` scrapes `/metrics`.
- `kubelet-cadvisor` scrapes `/metrics/cadvisor`. Its relabel rules are
  [copied from kube-prometheus-stack](https://github.com/prometheus-community/helm-charts/blob/4713c624771a48e99f16dec9eb55ec8204f06830/charts/kube-prometheus-stack/values.yaml#L1952).
  They drop samples that are less useful, always zero, overlapping with
  kube-state-metrics, from host network interfaces, or from cgroups with no pod.
- `kubelet-probes` scrapes `/metrics/probes`.

The blueprint's `description` under `blueprints.receivers.kubelet_metrics` in
`nktp/values.yaml` lists its parameters and the names of the default rules.

## Change the scrapes

The `jobs` and `metric_relabel_configs` parameters are maps, so your values file
sets only the entries you change. A new name adds an entry, an existing name
replaces it, and `null` removes it. Relabel rules apply in name order. Edit this
example and add it to your values file:

```yaml
daemonset:
  otelcol:
    config:
      receivers:
        blueprint/kubelet_metrics:
          jobs:
            kubelet-probes: null # Stop scraping /metrics/probes.
            kubelet-resource: /metrics/resource # Also scrape /metrics/resource.
          metric_relabel_configs:
            kubelet-cadvisor:
              spec: null # Keep the container_spec series.
              # Also drop series from the monitoring namespace.
              monitoring:
                source_labels: [namespace]
                regex: monitoring
                action: drop
```

To scrape less often, set the blueprint's `scrape_interval`, which defaults to
`30s`, and its `scrape_timeout`, which defaults to `10s` and must not exceed the
interval.

## Verify kubelet certificates

The certificate authorities that sign kubelet serving certificates, and the
subject alternative names in those certificates, vary between Kubernetes
distributions. For this reason, certificate verification is disabled by
default. Each kubelet certificate must cover the node IP that the collector
uses.

To enable verification, first create a ConfigMap in the NKTP release namespace
that contains the kubelet-serving CA. Edit the namespace and local certificate
path below before running:

```console
NKTP_NAMESPACE=nktp
KUBELET_CA_FILE=/path/to/kubelet-serving-ca.crt
kubectl create configmap kubelet-serving-ca \
  --namespace "$NKTP_NAMESPACE" \
  --from-file="ca.crt=$KUBELET_CA_FILE"
```

Then mount it into the collector. Add this volume to
`daemonset.kubernetes.volumes` and this mount to
`daemonset.kubernetes.volumeMounts`. These are lists, so copy the default
entries from `nktp/values.yaml` and add these to them:

```yaml
daemonset:
  kubernetes:
    volumes:
      # ...default volumes...
      - name: kubelet-serving-ca
        configMap:
          name: kubelet-serving-ca
          # If the CA is under a key other than ca.crt, map it to ca.crt:
          # items:
          #   - key: <key>
          #     path: ca.crt
    volumeMounts:
      # ...default volume mounts...
      - name: kubelet-serving-ca
        mountPath: /etc/nktp/kubelet-serving-ca
        readOnly: true
```

Finally, set the blueprint's `tls_config` parameter. It replaces the default,
which skips verification, in every job:

```yaml
daemonset:
  otelcol:
    config:
      receivers:
        blueprint/kubelet_metrics:
          tls_config:
            ca_file: /etc/nktp/kubelet-serving-ca/ca.crt
```

## Use with kube-prometheus-stack

When kube-prometheus-stack is installed alongside NKTP, disable its kubelet
ServiceMonitor only after NKTP scrapes the kubelet endpoints that you need and
their consumers have moved. This prevents scraping kubelet `/metrics` twice:

```yaml
kubelet:
  serviceMonitor:
    enabled: false
```

As a best-effort fallback, the DaemonSet Target Allocator excludes
ServiceMonitors with the conventional `app` labels
`kube-prometheus-stack-kubelet` and `prometheus-operator-kubelet`. This prevents
it from assigning a kubelet scrape that another system manages. ServiceMonitor
names and labels are configurable, so this fallback does not find every kubelet
ServiceMonitor.
