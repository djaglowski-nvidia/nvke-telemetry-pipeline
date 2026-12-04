# {{benchmark_title}}

{{environment_summary_and_optional_intro}}

{{chart_version_if_supplied}}

**Delivery qualification:** {{qualification_outcome_check_count_and_hold_duration}}. {{execution_status_if_available}}

## Designed load

{{plan_designed_load_description}}

## Qualification and interpretation

{{shared_plan_check_requirements}}

- {{plain_english_check_description}}

## Pipeline output throughput

{{output_boundary_and_sampling_description}}

| Signal | Avg items/s | Peak items/s | Avg MB/s | Peak MB/s |
| --- | --- | --- | --- | --- |
| {{signal}} | {{avg_items_s}} | {{peak_items_s}} | {{avg_mb_s}} | {{peak_mb_s}} |
| **Total** | - | - | **{{total_avg_mb_s}}** | **{{total_peak_mb_s}}** |

{{output_units_boundaries_and_total_explanation}}

## Per-component throughput

| Component | Signal | Peak exported items/s per pod | Peak exported items/s total | Peak serialized MB/s per pod | Peak serialized MB/s total |
| --- | --- | --- | --- | --- | --- |
| {{component}} | {{signal}} | {{peak_exported_items_s_per_pod}} | {{peak_exported_items_s_total}} | {{peak_serialized_mb_s_per_pod}} | {{peak_serialized_mb_s_total}} |

## Pipeline resource footprint

| Component | Pods | CPU request per pod cores | Total CPU requests cores | Memory request per pod GiB | Total memory requests GiB |
| --- | --- | --- | --- | --- | --- |
| {{component}} | {{pods}} | {{cpu_request_per_pod_cores}} | {{total_cpu_requests_cores}} | {{memory_request_per_pod_gib}} | {{total_memory_requests_gib}} |
| **Total (observed peak)** | **{{peak_pipeline_pods}}** | - | **{{peak_pipeline_cpu_requests_cores}}** | - | **{{peak_pipeline_memory_requests_gib}}** |

The total row counts Pods and sums requests across the pipeline at each complete evaluation for that column, then takes the maximum. Column peaks can occur at different times.

## Component performance

| Component | CPU requests cores | Avg CPU cores | Peak CPU cores | Avg CPU usage % | Peak CPU usage % | Memory requests GiB | Avg working set GiB | Peak working set GiB | Avg memory usage % | Peak memory usage % |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| {{component}} | {{cpu_requests_cores}} | {{avg_cpu_cores}} | {{peak_cpu_cores}} | {{avg_cpu_usage}} | {{peak_cpu_usage}} | {{memory_requests_gib}} | {{avg_working_set_gib}} | {{peak_working_set_gib}} | {{avg_memory_usage}} | {{peak_memory_usage}} |
