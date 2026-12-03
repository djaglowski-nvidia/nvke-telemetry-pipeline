// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build scale

package backendoutage

import (
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	otelv1 "github.com/open-telemetry/opentelemetry-operator/apis/v1beta1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/yaml"
)

// collectorOptions controls memory and sending-queue overrides for
// derived Collectors.
type collectorOptions struct {
	MemoryLimit   string
	MemoryRequest string
	GoMemLimit    string
	QueueBytes    int64
	QueuePercent  float64
}

type scraperOptions struct {
	collectorOptions
	Interval     time.Duration
	Image        string
	DisableBatch bool
}

func readCollector(path string) (*otelv1.OpenTelemetryCollector, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var collector otelv1.OpenTelemetryCollector
	if err := yaml.Unmarshal(data, &collector); err != nil {
		return nil, err
	}
	return &collector, nil
}

// collectorImage uses the upstream GHCR publication for official Docker
// Hub Collector references, preserving versions and custom registry
// references.
func collectorImage(image string) string {
	for _, prefix := range []string{"otel/", "docker.io/otel/", "index.docker.io/otel/"} {
		if !strings.HasPrefix(image, prefix) {
			continue
		}
		name := strings.TrimPrefix(image, prefix)
		for _, distribution := range []string{"opentelemetry-collector-k8s", "opentelemetry-collector-contrib"} {
			if name == distribution || strings.HasPrefix(name, distribution+":") || strings.HasPrefix(name, distribution+"@") {
				return "ghcr.io/open-telemetry/opentelemetry-collector-releases/" + name
			}
		}
	}
	return image
}

// deriveBackend preserves the native verification pipeline and gives Go
// an 80% memory target, leaving room for serialization and non-heap
// allocations.
func deriveBackend(source *otelv1.OpenTelemetryCollector, memory string) (*otelv1.OpenTelemetryCollector, error) {
	if source.Kind != "OpenTelemetryCollector" || source.Name != "outage-blackhole" || source.Spec.Resources.Limits == nil {
		return nil, fmt.Errorf("manifest requires outage-blackhole Collector with resource limits")
	}
	out := source.DeepCopy()
	if err := memoryLimit(&out.Spec.Resources, memory); err != nil {
		return nil, err
	}
	limit := out.Spec.Resources.Limits.Memory().Value()
	value := strconv.FormatInt(int64(float64(limit)*.8), 10)
	for i := range out.Spec.Env {
		if out.Spec.Env[i].Name == "GOMEMLIMIT" {
			out.Spec.Env[i].Value, out.Spec.Env[i].ValueFrom = value, nil
			return out, nil
		}
	}
	out.Spec.Env = append(out.Spec.Env, corev1.EnvVar{Name: "GOMEMLIMIT", Value: value})
	return out, nil
}

// memoryLimit clamps the request when shrinking a container's limit.
func memoryLimit(resources *corev1.ResourceRequirements, override string) error {
	memory := resources.Limits.Memory().DeepCopy()
	if override != "" {
		var err error
		memory, err = resource.ParseQuantity(override)
		if err != nil {
			return fmt.Errorf("memory limit must be a positive Kubernetes quantity: %w", err)
		}
	}
	if memory.Sign() <= 0 {
		return fmt.Errorf("memory limit must be positive")
	}
	if resources.Limits == nil {
		resources.Limits = corev1.ResourceList{}
	}
	resources.Limits[corev1.ResourceMemory] = memory
	if resources.Requests.Memory().Cmp(memory) > 0 {
		resources.Requests[corev1.ResourceMemory] = memory
	}
	return nil
}

// component confines dynamic decoding to native component settings. The
// Operator API types cover the CR and pipelines, but components remain
// extensible.
func component(group *otelv1.AnyConfig, name string) (map[string]any, error) {
	if group != nil {
		if object, ok := group.Object[name].(map[string]any); ok {
			return object, nil
		}
	}
	return nil, fmt.Errorf("component %s absent or not an object", name)
}

// onlyExporter returns the settings of a source's single exporter, whatever its
// ID.
func onlyExporter(group *otelv1.AnyConfig) (map[string]any, error) {
	if len(group.Object) == 1 {
		for name := range group.Object {
			return component(group, name)
		}
	}
	return nil, fmt.Errorf("source requires exactly one exporter")
}

// onlyReceiver returns the settings of a source's single receiver of a type,
// whatever its ID.
func onlyReceiver(group *otelv1.AnyConfig, receiverType string) (map[string]any, error) {
	if len(group.Object) == 1 {
		for name := range group.Object {
			if name == receiverType || strings.HasPrefix(name, receiverType+"/") {
				return component(group, name)
			}
		}
	}
	return nil, fmt.Errorf("source requires exactly one %s receiver", receiverType)
}

func sendingQueue(collector *otelv1.OpenTelemetryCollector) (map[string]any, error) {
	exporter, err := onlyExporter(&collector.Spec.Config.Exporters)
	if err != nil {
		return nil, err
	}
	queue, ok := exporter["sending_queue"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("sending queue absent")
	}
	return queue, nil
}

// configureGatewaySpike applies an optional spike override and reports
// the effective percentage-based memory-limiter thresholds.
func configureGatewaySpike(collector *otelv1.OpenTelemetryCollector, override int) (map[string]float64, error) {
	if override < -1 || override == 0 || override > 100 {
		return nil, fmt.Errorf("gateway spike percentage must be -1 to inherit or a positive integer below the hard limit")
	}
	var limiter map[string]any
	if processors := collector.Spec.Config.Processors; processors != nil {
		for name := range processors.Object {
			if name == "memory_limiter" || strings.HasPrefix(name, "memory_limiter/") {
				if limiter != nil {
					return nil, fmt.Errorf("gateway spike setting requires a single memory limiter")
				}
				var err error
				limiter, err = component(processors, name)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	hard, _ := limiter["limit_percentage"].(float64)
	absolute, _ := limiter["limit_mib"].(float64)
	spikeAbsolute, _ := limiter["spike_limit_mib"].(float64)
	if hard <= 0 || absolute > 0 || spikeAbsolute > 0 {
		if override != -1 {
			return nil, fmt.Errorf("gateway spike override requires a percentage-based memory limiter")
		}
		return nil, nil
	}
	spike, _ := limiter["spike_limit_percentage"].(float64)
	if override != -1 {
		spike = float64(override)
		if spike >= hard {
			return nil, fmt.Errorf("gateway spike percentage must be below hard limit %.0f%%", hard)
		}
		limiter["spike_limit_percentage"] = spike
	} else if spike == 0 {
		spike = hard * .2
	}
	return map[string]float64{"hard_limit_percentage": hard, "spike_limit_percentage": spike, "soft_limit_percentage": hard - spike}, nil
}

// deriveGateway creates an isolated copy of the installed Collector.
func deriveGateway(source *otelv1.OpenTelemetryCollector, options collectorOptions) (*otelv1.OpenTelemetryCollector, error) {
	return deriveCollector(source, options, "outage-gateway", "otlp", "outage-blackhole-collector:4317")
}

// deriveCollector copies an installed Collector into a single-replica
// test Deployment, retaining processing settings and retargeting its
// transport.
func deriveCollector(source *otelv1.OpenTelemetryCollector, options collectorOptions, name, receiverName, endpoint string) (*otelv1.OpenTelemetryCollector, error) {
	if options.QueueBytes < 0 || math.IsNaN(options.QueuePercent) || options.QueuePercent < 0 || options.QueuePercent > 100 || (options.QueueBytes > 0 && options.QueuePercent > 0) {
		return nil, fmt.Errorf("queue bytes must be nonnegative and percentage in [0,100]; choose only one override")
	}
	derived := source.DeepCopy()
	spec := &derived.Spec
	sourceMemory := spec.Resources.Limits.Memory().Value()
	if sourceMemory <= 0 {
		return nil, fmt.Errorf("%s source: memory limit must be positive", name)
	}
	if _, exists := spec.Resources.Limits[corev1.ResourceCPU]; !exists {
		return nil, fmt.Errorf("%s source: CPU limit required", name)
	}
	if err := memoryLimit(&spec.Resources, options.MemoryLimit); err != nil {
		return nil, err
	}
	if options.MemoryRequest != "" {
		request, err := resource.ParseQuantity(options.MemoryRequest)
		if err != nil || request.Sign() <= 0 || request.Cmp(*spec.Resources.Limits.Memory()) > 0 {
			return nil, fmt.Errorf("memory request must be positive and no greater than the memory limit")
		}
		if spec.Resources.Requests == nil {
			spec.Resources.Requests = corev1.ResourceList{}
		}
		spec.Resources.Requests[corev1.ResourceMemory] = request
	}
	if err := scaleRuntime(spec, sourceMemory, options.MemoryLimit != "", options.GoMemLimit); err != nil {
		return nil, err
	}
	config := &spec.Config
	if len(config.Exporters.Object) != 1 || len(config.Receivers.Object) != 1 || config.Service.Pipelines == nil {
		return nil, fmt.Errorf("%s source requires only otlp_grpc export, %s input, and service pipelines", name, receiverName)
	}
	if err := configureQueue(derived, options, sourceMemory); err != nil {
		return nil, err
	}
	// The isolated Deployment uses memory queues unless the test storage flag
	// attaches its own PVC; source claim templates and mounts are not copied.
	if err := isolateQueueStorage(spec); err != nil {
		return nil, err
	}
	if err := isolateTransport(config, receiverName, endpoint); err != nil {
		return nil, err
	}
	configureProfiling(config)
	return &otelv1.OpenTelemetryCollector{
		TypeMeta:   metav1.TypeMeta{APIVersion: otelv1.GroupVersion.String(), Kind: "OpenTelemetryCollector"},
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: otelv1.OpenTelemetryCollectorSpec{
			Mode: otelv1.ModeDeployment, Config: *config,
			OpenTelemetryCommonFields: otelv1.OpenTelemetryCommonFields{
				Image: collectorImage(spec.Image), Resources: spec.Resources, Env: spec.Env,
				NodeSelector: spec.NodeSelector, Tolerations: spec.Tolerations,
				Replicas: ptr.To(int32(1)), TerminationGracePeriodSeconds: ptr.To(int64(5)),
			},
		},
	}, nil
}

// storageExtensionID resolves literal IDs and exact environment references from
// literal Collector env values. Runner environment and Pod-dependent values
// cannot identify source storage reliably in the isolated namespace.
func storageExtensionID(reference string, env []corev1.EnvVar) (string, error) {
	if !strings.Contains(reference, "$") {
		return reference, nil
	}
	if strings.HasPrefix(reference, "${env:") && strings.HasSuffix(reference, "}") {
		name := strings.TrimSuffix(strings.TrimPrefix(reference, "${env:"), "}")
		for _, variable := range env {
			if variable.Name == name && variable.ValueFrom == nil && variable.Value != "" && !strings.Contains(variable.Value, "$") {
				return variable.Value, nil
			}
		}
	}
	return "", fmt.Errorf("cannot resolve storage reference %q: use a literal extension ID or ${env:NAME} with a nonempty literal Collector env value", reference)
}

// isolateQueueStorage removes only storage owned exclusively by the test queue.
// Other consumers need their own isolation strategy before it can be removed.
func isolateQueueStorage(spec *otelv1.OpenTelemetryCollectorSpec) error {
	collector := &otelv1.OpenTelemetryCollector{Spec: *spec}
	queue, err := sendingQueue(collector)
	if err != nil {
		return err
	}
	reference, exists := queue["storage"]
	if !exists || reference == nil || reference == "" {
		delete(queue, "storage")
		return nil
	}
	text, ok := reference.(string)
	if !ok {
		return fmt.Errorf("queue storage must be an extension ID string")
	}
	storage, err := storageExtensionID(text, spec.Env)
	if err != nil {
		return err
	}
	config := &spec.Config
	if config.Extensions == nil {
		return fmt.Errorf("queue storage extension %q is absent", storage)
	}
	if _, exists := config.Extensions.Object[storage]; !exists {
		return fmt.Errorf("queue storage extension %q is absent", storage)
	}
	delete(queue, "storage")
	var check func(any, string) error
	check = func(value any, path string) error {
		switch value := value.(type) {
		case map[string]any:
			for key, child := range value {
				if key == "storage" && child != nil && child != "" {
					reference, ok := child.(string)
					if !ok {
						return fmt.Errorf("%s.storage must be an extension ID string", path)
					}
					id, err := storageExtensionID(reference, spec.Env)
					if err != nil {
						return fmt.Errorf("%s.storage: %w", path, err)
					}
					if id == storage {
						return fmt.Errorf("shared queue storage %q is unsupported: also referenced by %s.storage", storage, path)
					}
				}
				if err := check(child, path+"."+key); err != nil {
					return err
				}
			}
		case []any:
			for i, child := range value {
				if err := check(child, fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for name, group := range map[string]*otelv1.AnyConfig{
		"receivers": &config.Receivers, "processors": config.Processors,
		"exporters": &config.Exporters, "connectors": config.Connectors, "extensions": config.Extensions,
	} {
		if group != nil {
			if err := check(group.Object, name); err != nil {
				return err
			}
		}
	}
	var extensions []string
	for _, reference := range config.Service.Extensions {
		id, err := storageExtensionID(reference, spec.Env)
		if err != nil {
			return err
		}
		if id != storage {
			extensions = append(extensions, reference)
		}
	}
	delete(config.Extensions.Object, storage)
	config.Service.Extensions = extensions
	return nil
}

// scaleRuntime applies an explicit GOMEMLIMIT or preserves its source ratio
// when resizing. Environment references must resolve in the test namespace.
func scaleRuntime(spec *otelv1.OpenTelemetryCollectorSpec, sourceMemory int64, resize bool, override string) error {
	if len(spec.EnvFrom) > 0 {
		return fmt.Errorf("envFrom cannot be resolved in isolated namespace")
	}
	if override != "" && override != "off" {
		limit, err := resource.ParseQuantity(strings.TrimSuffix(override, "B"))
		if err != nil || limit.Sign() <= 0 {
			return fmt.Errorf("GOMEMLIMIT override must be a positive byte quantity or off")
		}
		override = strconv.FormatInt(limit.Value(), 10)
	}
	found := false
	for i := range spec.Env {
		entry := &spec.Env[i]
		if entry.Name == "GOMEMLIMIT" && override != "" {
			entry.Value, entry.ValueFrom = override, nil
			found = true
			continue
		}
		if entry.ValueFrom != nil && (entry.ValueFrom.SecretKeyRef != nil || entry.ValueFrom.ConfigMapKeyRef != nil) {
			return fmt.Errorf("external environment references cannot be isolated")
		}
		if resize && entry.Name == "GOMEMLIMIT" && entry.Value != "off" {
			limit, err := resource.ParseQuantity(strings.TrimSuffix(entry.Value, "B"))
			if err != nil || limit.Sign() <= 0 || entry.ValueFrom != nil {
				return fmt.Errorf("memory override requires a literal GOMEMLIMIT byte quantity or off")
			}
			entry.Value = strconv.FormatInt(int64(float64(limit.Value())*float64(spec.Resources.Limits.Memory().Value())/float64(sourceMemory)), 10)
		}
	}
	if override != "" && !found {
		spec.Env = append(spec.Env, corev1.EnvVar{Name: "GOMEMLIMIT", Value: override})
	}
	if resize && spec.Config.Processors != nil {
		for name := range spec.Config.Processors.Object {
			if name == "memory_limiter" || strings.HasPrefix(name, "memory_limiter/") {
				limiter, err := component(spec.Config.Processors, name)
				if err != nil {
					return err
				}
				for _, key := range []string{"limit_mib", "spike_limit_mib"} {
					if limit, _ := limiter[key].(float64); limit > 0 {
						return fmt.Errorf("memory override requires a percentage-based memory limiter")
					}
				}
			}
		}
	}
	return nil
}

// configureQueue applies a byte or percentage override, otherwise
// preserving the source queue-to-memory ratio when resizing.
func configureQueue(collector *otelv1.OpenTelemetryCollector, options collectorOptions, sourceMemory int64) error {
	queue, err := sendingQueue(collector)
	if err != nil {
		return err
	}
	if options.QueueBytes == 0 && options.QueuePercent == 0 && options.MemoryLimit == "" {
		return nil
	}
	if queue["sizer"] != "bytes" {
		return fmt.Errorf("queue override requires bytes sizer")
	}
	capacity := options.QueueBytes
	memory := collector.Spec.Resources.Limits.Memory().Value()
	if capacity == 0 {
		if options.QueuePercent > 0 {
			capacity = int64(float64(memory) * options.QueuePercent / 100)
		} else {
			oldCapacity, _ := queue["queue_size"].(float64)
			capacity = int64(oldCapacity * float64(memory) / float64(sourceMemory))
		}
		if capacity <= 0 {
			return fmt.Errorf("derived queue capacity must be at least one byte")
		}
	}
	queue["queue_size"] = float64(capacity)
	return nil
}

// isolateTransport redirects OTLP export within the test namespace and
// removes inbound TLS, rejecting source authentication settings.
func isolateTransport(config *otelv1.Config, receiverName, endpoint string) error {
	exporter, err := onlyExporter(&config.Exporters)
	if err != nil {
		return err
	}
	if exporter["auth"] != nil || exporter["headers"] != nil {
		return fmt.Errorf("authenticated exporter cannot be copied into an isolated test")
	}
	receiver, err := onlyReceiver(&config.Receivers, receiverName)
	if err != nil {
		return err
	}
	if receiverName == "otlp" {
		protocols, _ := receiver["protocols"].(map[string]any)
		grpc, ok := protocols["grpc"].(map[string]any)
		if !ok {
			return fmt.Errorf("OTLP/gRPC receiver absent")
		}
		if grpc["auth"] != nil {
			return fmt.Errorf("authenticated receiver cannot be isolated")
		}
		delete(grpc, "tls")
		grpc["endpoint"] = "0.0.0.0:4317"
	}
	exporter["endpoint"], exporter["tls"] = endpoint, map[string]any{"insecure": true}
	return nil
}

func configureProfiling(config *otelv1.Config) {
	if config.Extensions == nil {
		config.Extensions = &otelv1.AnyConfig{}
	}
	if config.Extensions.Object == nil {
		config.Extensions.Object = map[string]any{}
	}
	config.Extensions.Object["pprof"] = map[string]any{"endpoint": "127.0.0.1:1777"}
	if !slices.Contains(config.Service.Extensions, "pprof") {
		config.Service.Extensions = append(config.Service.Extensions, "pprof")
	}
	config.Service.Telemetry = &otelv1.AnyConfig{Object: map[string]any{
		"metrics": map[string]any{"level": "detailed", "readers": []any{map[string]any{"pull": map[string]any{"exporter": map[string]any{"prometheus": map[string]any{"host": "0.0.0.0", "port": float64(8888)}}}}}},
		"traces":  map[string]any{"level": "none"},
	}}
}

// deriveScraper retargets the installed scraper to the test payload, applying
// requested overrides.
func deriveScraper(source, instrumentation *otelv1.OpenTelemetryCollector, options scraperOptions) (*otelv1.OpenTelemetryCollector, error) {
	if options.Interval <= 0 {
		return nil, fmt.Errorf("scrape interval must be positive")
	}
	out, err := deriveCollector(source, options.collectorOptions, "outage-scraper", "prometheus", "outage-gateway-collector:4317")
	if err != nil {
		return nil, err
	}
	if options.Image != "" {
		out.Spec.Image = options.Image
	}
	if err := configureScrape(&out.Spec.Config, &instrumentation.Spec.Config, options.Interval); err != nil {
		return nil, err
	}
	if err := configureBatch(&out.Spec.Config, options.DisableBatch); err != nil {
		return nil, err
	}
	return out, nil
}

// configureScrape replaces source targets with the test job while
// retaining the source Prometheus receiver settings.
func configureScrape(config, instrumentation *otelv1.Config, interval time.Duration) error {
	receiver, err := component(&config.Receivers, "prometheus")
	if err != nil {
		return err
	}
	delete(receiver, "target_allocator")
	scrapeConfig, ok := receiver["config"].(map[string]any)
	if !ok {
		return fmt.Errorf("source Prometheus scrape config absent")
	}
	testReceiver, err := component(&instrumentation.Receivers, "prometheus")
	if err != nil {
		return err
	}
	// Copy instrumentation as well as the source; callers can reuse both inputs.
	jobConfig := (&otelv1.AnyConfig{Object: testReceiver}).DeepCopy().Object
	jobs := jobConfig["config"].(map[string]any)["scrape_configs"].([]any)
	job := jobs[0].(map[string]any)
	job["scrape_interval"], job["scrape_timeout"] = interval.String(), min(interval, 10*time.Second).String()
	scrapeConfig["scrape_configs"] = []any{job}
	return nil
}

// configureBatch optionally removes batch processors while preserving exporter
// queue batching.
func configureBatch(config *otelv1.Config, disableBatch bool) error {
	if config.Processors == nil {
		config.Processors = &otelv1.AnyConfig{Object: map[string]any{}}
	}
	pipeline := config.Service.Pipelines["metrics"]
	if pipeline == nil {
		return fmt.Errorf("source requires a metrics pipeline")
	}
	var processors []string
	for _, name := range pipeline.Processors {
		if disableBatch && (name == "batch" || strings.HasPrefix(name, "batch/")) {
			delete(config.Processors.Object, name)
		} else {
			processors = append(processors, name)
		}
	}
	pipeline.Processors = processors
	return nil
}

// earlyAccept reports whether a pipeline accepts points before its exporter
// enqueues them, as the batch processor and a queue_batch processor that does
// not wait for the result do.
func earlyAccept(config *otelv1.Config) bool {
	for _, pipeline := range config.Service.Pipelines {
		for _, name := range pipeline.Processors {
			switch kind, _, _ := strings.Cut(name, "/"); kind {
			case "batch":
				return true
			case "queue_batch":
				var settings map[string]any
				if config.Processors != nil {
					settings, _ = config.Processors.Object[name].(map[string]any)
				}
				if wait, _ := settings["wait_for_result"].(bool); !wait {
					return true
				}
			}
		}
	}
	return false
}

// testManifest supplies a small installed Collector independent of
// chart defaults. Expected manifests below describe the isolation changes in
// full.
func testManifest(t *testing.T, receiver string) *otelv1.OpenTelemetryCollector {
	t.Helper()
	data := fmt.Sprintf(`spec:
  image: example/collector:tag
  replicas: 2
  additionalContainers: [{name: sidecar}]
  resources:
    limits: {memory: 8Gi, cpu: "4"}
    requests: {memory: 2Gi, cpu: 200m}
  env: [{name: GOMEMLIMIT, value: 6GiB}, {name: GOGC, value: "50"}]
  config:
    extensions:
      file_storage/queue: {directory: /production/queue}
    receivers: {%s}
    processors:
      memory_limiter: {limit_percentage: 80, spike_limit_percentage: 25}
      batch: {send_batch_size: 100}
    exporters:
      otlp_grpc:
        endpoint: production:4317
        sending_queue: {storage: file_storage/queue, sizer: bytes, queue_size: 16777216, block_on_overflow: true, num_consumers: 32, batch: {flush_timeout: 1s}}
        retry_on_failure: {enabled: true}
    service:
      extensions: [file_storage/queue]
      pipelines:
        metrics: {receivers: [%s], processors: [memory_limiter, batch], exporters: [otlp_grpc]}
`, receiver, strings.SplitN(receiver, ":", 2)[0])
	var out otelv1.OpenTelemetryCollector
	require.NoError(t, yaml.Unmarshal([]byte(data), &out))
	return &out
}

type collectorExpectation struct {
	memory, request, runtime, image string
	queue                           int64
	spike                           int
}

func testExpected(t *testing.T, name, receiver, destination string, want collectorExpectation) *otelv1.OpenTelemetryCollector {
	t.Helper()
	var expected otelv1.OpenTelemetryCollector
	require.NoError(t, yaml.Unmarshal([]byte(fmt.Sprintf(`apiVersion: opentelemetry.io/v1beta1
kind: OpenTelemetryCollector
metadata: {name: %s}
spec:
  mode: deployment
  replicas: 1
  terminationGracePeriodSeconds: 5
  image: %s
  resources:
    limits: {memory: %s, cpu: "4"}
    requests: {memory: %s, cpu: 200m}
  env: [{name: GOMEMLIMIT, value: "%s"}, {name: GOGC, value: "50"}]
  config:
    receivers: {%s}
    processors:
      memory_limiter: {limit_percentage: 80, spike_limit_percentage: %d}
      batch: {send_batch_size: 100}
    exporters:
      otlp_grpc:
        endpoint: %s
        tls: {insecure: true}
        sending_queue: {sizer: bytes, queue_size: %d, block_on_overflow: true, num_consumers: 32, batch: {flush_timeout: 1s}}
        retry_on_failure: {enabled: true}
    extensions:
      pprof: {endpoint: "127.0.0.1:1777"}
    service:
      extensions: [pprof]
      telemetry:
        metrics:
          level: detailed
          readers: [{pull: {exporter: {prometheus: {host: 0.0.0.0, port: 8888}}}}]
        traces: {level: none}
      pipelines:
        metrics: {receivers: [%s], processors: [memory_limiter, batch], exporters: [otlp_grpc]}
`, name, want.image, want.memory, want.request, want.runtime, receiver, want.spike, destination, want.queue, strings.SplitN(receiver, ":", 2)[0])), &expected))
	return &expected
}

func TestGatewayDerivation(t *testing.T) {
	source := testManifest(t, `otlp: {protocols: {grpc: {tls: {cert_file: /production/tls.crt}, max_recv_msg_size_mib: 8}}}`)
	original := source.DeepCopy()
	for _, test := range []struct {
		name, memory, request, runtime       string
		bytes                                int64
		percent                              float64
		spike                                int
		wantMemory, wantRequest, wantRuntime string
		wantQueue                            int64
		wantSpike                            int
	}{
		{"inherited", "", "", "", 0, 0, -1, "8Gi", "2Gi", "6GiB", 16 << 20, 25},
		{"scaled ratio", "1Gi", "", "", 0, 0, -1, "1Gi", "1Gi", "805306368", 2 << 20, 25},
		{"combined overrides", "1Gi", "", "", 0, 25, 16, "1Gi", "1Gi", "805306368", 256 << 20, 16},
		{"absolute queue", "", "", "", 64 << 20, 0, -1, "8Gi", "2Gi", "6GiB", 64 << 20, 25},
		{"watchdog memory", "1Gi", "256Mi", "192MiB", 257698038, 0, -1, "1Gi", "256Mi", "201326592", 257698038, 25},
	} {
		t.Run(test.name, func(t *testing.T) {
			actual, err := deriveGateway(source, collectorOptions{MemoryLimit: test.memory, MemoryRequest: test.request, GoMemLimit: test.runtime, QueueBytes: test.bytes, QueuePercent: test.percent})
			require.NoError(t, err)
			settings, err := configureGatewaySpike(actual, test.spike)
			require.NoError(t, err)
			expected := testExpected(t, "outage-gateway", `otlp: {protocols: {grpc: {endpoint: "0.0.0.0:4317", max_recv_msg_size_mib: 8}}}`, "outage-blackhole-collector:4317", collectorExpectation{
				memory: test.wantMemory, request: test.wantRequest, runtime: test.wantRuntime,
				image: "example/collector:tag", queue: test.wantQueue, spike: test.wantSpike,
			})
			assert.Equal(t, expected, actual)
			assert.Equal(t, map[string]float64{"hard_limit_percentage": 80, "spike_limit_percentage": float64(test.wantSpike), "soft_limit_percentage": float64(80 - test.wantSpike)}, settings)
		})
	}
	assert.Equal(t, original, source, "derivation must not mutate the installed Collector")
	// A blueprint receiver has a scoped ID and its own pipeline before a connector.
	blueprint := source.DeepCopy()
	config := &blueprint.Spec.Config
	config.Receivers.Object = map[string]any{"otlp/(rcv/otlp_internal)": config.Receivers.Object["otlp"]}
	config.Connectors = &otelv1.AnyConfig{Object: map[string]any{"forward/rcv/otlp_internal": map[string]any{}}}
	config.Service.Pipelines["metrics"].Receivers = []string{"forward/rcv/otlp_internal"}
	config.Service.Pipelines["metrics/(rcv/otlp_internal)"] = &otelv1.Pipeline{Receivers: []string{"otlp/(rcv/otlp_internal)"}, Exporters: []string{"forward/rcv/otlp_internal"}}
	actual, err := deriveGateway(blueprint, collectorOptions{})
	require.NoError(t, err)
	grpc := actual.Spec.Config.Receivers.Object["otlp/(rcv/otlp_internal)"].(map[string]any)["protocols"].(map[string]any)["grpc"].(map[string]any)
	assert.Equal(t, "0.0.0.0:4317", grpc["endpoint"])
	assert.NotContains(t, grpc, "tls")
}

func TestScraperDerivation(t *testing.T) {
	source := testManifest(t, `prometheus: {target_allocator: {endpoint: production}, config: {global: {sample_limit: 200000}, scrape_configs: [{job_name: production}]}}`)
	instrumentation, err := readCollector("scraper.yaml")
	require.NoError(t, err)
	for _, test := range []struct {
		name, memory, image                             string
		percent                                         float64
		disableBatch                                    bool
		wantMemory, wantRequest, wantRuntime, wantImage string
		wantQueue                                       int64
	}{
		{"inherited", "", "", 0, false, "8Gi", "2Gi", "6GiB", "example/collector:tag", 16 << 20},
		{"combined overrides", "1Gi", "example/custom:tag", 25, true, "1Gi", "1Gi", "805306368", "example/custom:tag", 256 << 20},
	} {
		t.Run(test.name, func(t *testing.T) {
			actual, err := deriveScraper(source, instrumentation, scraperOptions{
				collectorOptions: collectorOptions{MemoryLimit: test.memory, QueuePercent: test.percent},
				Interval:         2 * time.Second, Image: test.image, DisableBatch: test.disableBatch,
			})
			require.NoError(t, err)
			expected := testExpected(t, "outage-scraper", `prometheus: {config: {global: {sample_limit: 200000}, scrape_configs: [{job_name: outage-scrape-server, metrics_path: /cgi-bin/metrics, scrape_interval: 2s, scrape_timeout: 2s, fallback_scrape_protocol: PrometheusText0.0.4, static_configs: [{targets: ["outage-scrape-server:8080"]}]}]}}`, "outage-gateway-collector:4317", collectorExpectation{
				memory: test.wantMemory, request: test.wantRequest, runtime: test.wantRuntime,
				image: test.wantImage, queue: test.wantQueue, spike: 25,
			})
			if test.disableBatch {
				delete(expected.Spec.Config.Processors.Object, "batch")
				expected.Spec.Config.Service.Pipelines["metrics"].Processors = []string{"memory_limiter"}
			}
			assert.Equal(t, expected, actual)
		})
	}
	installed := source.DeepCopy()
	installed.Spec.Image = "ghcr.io/open-telemetry/opentelemetry-collector-releases/opentelemetry-collector-k8s:0.166.0"
	actual, err := deriveScraper(installed, instrumentation, scraperOptions{Interval: 2 * time.Second})
	require.NoError(t, err)
	assert.Equal(t, installed.Spec.Image, actual.Spec.Image, "the scraper runs the installed Collector's image")
	// A blueprint exporter has a scoped ID and its own pipeline after a connector.
	blueprint := source.DeepCopy()
	config := &blueprint.Spec.Config
	config.Exporters.Object = map[string]any{"otlp_grpc/metrics/(exp/otlp_gateway)": config.Exporters.Object["otlp_grpc"]}
	config.Connectors = &otelv1.AnyConfig{Object: map[string]any{"forward/exp/otlp_gateway": map[string]any{}}}
	config.Service.Pipelines["metrics"].Exporters = []string{"forward/exp/otlp_gateway"}
	config.Service.Pipelines["metrics/(exp/otlp_gateway)"] = &otelv1.Pipeline{Receivers: []string{"forward/exp/otlp_gateway"}, Exporters: []string{"otlp_grpc/metrics/(exp/otlp_gateway)"}}
	actual, err = deriveScraper(blueprint, instrumentation, scraperOptions{Interval: 2 * time.Second})
	require.NoError(t, err)
	assert.Equal(t, "outage-gateway-collector:4317", actual.Spec.Config.Exporters.Object["otlp_grpc/metrics/(exp/otlp_gateway)"].(map[string]any)["endpoint"])
}

func TestBackendDerivation(t *testing.T) {
	source, err := readCollector("collectors.yaml")
	require.NoError(t, err)
	actual, err := deriveBackend(source, "64Mi")
	require.NoError(t, err)
	expected := source.DeepCopy()
	expected.Spec.Resources.Limits[corev1.ResourceMemory] = resource.MustParse("64Mi")
	expected.Spec.Resources.Requests[corev1.ResourceMemory] = resource.MustParse("64Mi")
	expected.Spec.Env = []corev1.EnvVar{{Name: "GOGC", Value: "50"}, {Name: "GOMEMLIMIT", Value: "53687091"}}
	assert.Equal(t, expected, actual, "resizing must preserve the verification pipeline")
}

// TestEarlyAccept treats batch processors, and queue_batch processors that do
// not wait for the result, as accepting points before the exporter enqueues
// them.
func TestEarlyAccept(t *testing.T) {
	for _, test := range []struct {
		processors, pipeline string
		want                 bool
	}{
		{`{memory_limiter: {}}`, `[memory_limiter]`, false},
		{`{memory_limiter: {}, batch: {}}`, `[memory_limiter, batch]`, true},
		{`{queue_batch: {}}`, `[queue_batch]`, true},
		{`{queue_batch/split: {wait_for_result: true}}`, `[queue_batch/split]`, false},
	} {
		var config otelv1.Config
		require.NoError(t, yaml.Unmarshal([]byte(fmt.Sprintf("processors: %s\nservice: {pipelines: {metrics: {receivers: [prometheus], processors: %s, exporters: [otlp_grpc]}}}", test.processors, test.pipeline)), &config))
		assert.Equal(t, test.want, earlyAccept(&config), test.pipeline)
	}
}
