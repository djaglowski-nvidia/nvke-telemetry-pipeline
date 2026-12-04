---
name: nktp-scale-report
description: Generate a Markdown benchmark report from NKTP scale test JSON written with -report, including partial runs. Use the saved measurements and their result labels.
---

# NKTP scale report

Read the supplied `report.json` and the matching plan when provided. Use the embedded `plan_source` otherwise. Fill [the report template](assets/report-template.md) offline. Accept an optional output path, environment description, introductory prose, and NKTP chart version. Accept a stage or interval override for the calculation. Summarize the output paths and material data gaps when returning the report.

Use the supplied Markdown output path as given. By default, replace the input JSON's final extension with `.md` and write beside the input. For example, `run.v2.json` yields `run.v2.md`. Save `<stem>-calc.py` and `<stem>-evidence.json` in the Markdown directory. Remove only the Markdown filename's final extension for the stem, keeping `run.v2` in the example. Use the entire filename if it has no extension. Check all three resolved paths before writing. Ask for a different output path if any output resolves to the input JSON, or if any other output already exists and the user has not requested replacement.

## Select the calculation window and write the opening

- Inspect version, plan, stages, query IDs, units, label keys, timestamps, and error fields with local Python. Keep raw observation arrays out of the conversation. Support version `1` for any scale plan. Check that a supplied plan matches the saved plan name and the selected stage where present. Use the requested stage or select the sole stage with applicable measurements. Ask which stage to use if several fit. If the selected stage has no observations, report the recorded outcome and mark its measurements unavailable.
- Put the optional environment description, intro, and chart version before Designed load. Omit unused lines. If supplied in the machine report, summarize Kubernetes version and distribution, node counts, selected group labels, capacity, and allocatable resources. Version 1 reports may omit these facts. Keep distinct hardware capacities visible and present actual placement only when supported by recorded observations. Leave cluster identifiers, kubeconfig context names, snapshot times, and Collector image digests out of the summary. The plan's intended worker count is not cluster inventory. Keep the run ID, stage name, and reporting interval only in the calculation evidence.
- Copy the resolved `description` into Designed load.
- In Qualification and interpretation, emit check bullets in ascending lexicographic query ID order from the selected stage's saved `queries` map. Copy each saved `check.description` verbatim with a `- ` prefix. Skip queries without checks. For checks without saved descriptions, use supported plain English from the matching plan and saved arguments, or omit the bullet if those sources cannot support one. Read holds from `check.for` and describe shared holds once. Distinguish those holds from Prometheus rate windows.
- Take qualification from the framework results in the selected stage. A qualified measurement has completion checks with the same `fired_at` and no measurement error, competing fired failure check, or error in that evaluation round. Failed or unconfirmed measurements are unqualified. If the selected stage defines no completion checks, state that delivery qualification was not evaluated. State the outcome and, when applicable, the completion check count and hold duration. Omit check firing timestamps from the qualification line and keep them in the calculation evidence. Report overall or generator errors separately, since cleanup can fail after qualification.
- For a qualified measurement, default to the interval ending at the common firing time and starting one shared `check.for` duration earlier. Parse Go duration strings such as `30m0s`. If there is no single shared hold, use an explicit interval or record the available observation span as the basis in the evidence. Use an explicit interval or the observed span for unqualified measurements. Leave the interval unavailable when there is no timing evidence. Select samples inclusively by `evaluated_at`. Explain in Pipeline output throughput that rolling rate windows can include earlier samples.

## Calculate the four tables

Write and run a local Python script over `stages[].report.queries`. Read the query IDs below directly from the report. Check units and result labels before assigning samples to a table. Leave missing or ambiguous inputs unavailable. Each useful observation is a vector of entries with `metric` labels and a `[sample_timestamp, value]` pair. Align on `evaluated_at`. Exclude errored or warned observations and unusable samples. Preserve measured zero. Deduplicate identical samples for the same measurement identity and time. Record conflicts, missing dimensions, and incomplete coverage in the evidence. Use `-` for unsupported values.

| Query ID | Expected unit | Use |
| --- | --- | --- |
| `exporter_sent_metrics` | `points/s` | Successful metrics exports |
| `exporter_sent_logs` | `records/s` | Successful log exports, including Events at the gateway |
| `exporter_sent_spans` | `spans/s` | Successful span exports |
| `serialized_bytes` | `bytes/s` | Optional enqueued serialized bytes from `otelcol_exporter_enqueue_size_bytes_sum` |
| `pod_inventory` | `info` | Pod identity and node placement |
| `producer_placement` | `pods` | Workload worker nodes |
| `component_cpu_requests`, `component_cpu` | `cores` | Per-container requests and usage |
| `component_memory_requests`, `component_working_set` | `bytes` | Per-container requests and working set |

**Throughput.** Select workload series from the throughput queries by the `job` and `exporter` pairs below. A route without matching labels stays unavailable.

| `job` | `exporter` | Signal |
| --- | --- | --- |
| `nktp-daemonset` | `otlp_grpc/metrics`, `otlp_grpc/logs`, `otlp_grpc/traces` | Corresponding signal |
| `nktp-large-target-metrics`, `nktp-nodeless-metrics` | `otlp_grpc` | Metrics |
| `nktp-cluster-events` | `otlp_grpc` | Logs (Events) |
| `nktp-gateway-metrics`, `nktp-gateway-logs`, `nktp-gateway-traces` | `otlp_grpc` | Corresponding signal |

Use confirmed observations of the plan's workload output hop for Pipeline output throughput. Use gateway output when the gateway is the last collector. Sum matching rates at each timestamp before taking arithmetic Avg and Peak. For Per-component throughput, sum matching series within each Pod and timestamp for the individual Pod peak. Calculate the component peak by summing across its Pods at each timestamp and taking the maximum. Use `pod` or the Pod name carried by `service_instance_id` or `instance` when supported by the recorded identity. If Pod identity is unavailable, leave the individual peak unavailable. For the daemonset worker and system split, join Pod-to-node inventory to the run's worker set from `producer_placement`. Keep the daemonset unsplit when placement evidence cannot support the split.

Populate MB/s only from matching enqueue-byte observations, using decimal MB. For the pipeline byte Total, sum signal byte rates from the chosen output hop at common timestamps before calculating Avg and Peak. Keep `-` for both item totals. Count Events with Logs when the output rate already includes them. State the actual item and byte boundaries in the pipeline throughput prose. Missing byte rates stay `-`, including the byte Total.

**Resource footprint.** Include the collector components in the observed pipeline, with their sidecars. Apply the same daemonset split to resource rows when placement evidence supports it. Use `pod_inventory` to count distinct Pods by component at each timestamp and show the maximum count. Join requests by evaluation, namespace, Pod, and container. Use per-Pod requests from the evidenced request profile. Split differing request profiles into separate rows.

A usable Pod count, including measured zero, requires at least one evaluation with complete inventory for that row. Count zero when complete inventory confirms that a known row has no Pods at that evaluation. For each row, take the Pod maximum and each resource request total maximum separately. Use only evaluations with complete inventory for that row and, for each request total, complete matching requests for that resource. A row that contains Pods during the window needs at least one evaluation with Pods and complete requests for the resource to report its request maximum.

For **Total (observed peak)**, count distinct Pods and sum their CPU and memory requests across all in-scope components at each `evaluated_at`. Use inventory and requests from that same evaluation. Skip the evaluation if in-scope Pod inventory is incomplete. For each resource, skip the evaluation if any in-scope Pod lacks a complete matching request, including its main container and sidecars. Take the maximum separately for each column over the selected window. The three peaks may come from different timestamps. Component rows can include evaluations with complete coverage for that row when the pipeline lacks complete coverage. Show `-` for a Total column if it has no complete evaluation, even when individual component rows have values.

Use `-` for unavailable values and for the per-Pod cells of the Total row. Use binary GiB for memory.

**Component performance.** Sum the observed main and sidecar container usage within each complete Pod sample. Derive completeness from the containers expected for that Pod. Calculate Avg across observed Pod samples and Peak from the highest individual Pod sample. Divide each Pod's usage by its matching positive request to obtain the corresponding percentage sample, then calculate Avg and Peak of those percentages. Keep separate rows for different request profiles. Leave an unavailable denominator or sample unavailable rather than filling it with zero.

## Verify the result

Use the template's four table headers and section order. Check that the opening contains only the title, optional context and chart version, qualification outcome, and any execution errors. Use the template’s calculation note after Pipeline resource footprint. Keep the other table prose in Pipeline output throughput. Remove unused placeholders, use `-` in unavailable table cells, and keep evidence outside the Markdown. Avoid em dashes and semicolons in report prose. Check table widths and totals before returning the report. Spot-check an output signal peak, a pipeline footprint peak, and a Pod's usage percentage against the saved JSON when available. Retain the selected window, source query IDs, coverage gaps, and calculated values in the evidence.
