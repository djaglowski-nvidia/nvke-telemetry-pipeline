// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package integration

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/yaml"
	syaml "sigs.k8s.io/yaml"
)

// TestDependencyInventory checks the rendered receiver and processor chain against
// a local API fixture. Installation evidence must remain separate from API errors,
// and a later permission failure must replace the HTTP status on the same series.
func TestDependencyInventory(t *testing.T) {
	rendered := command(t, "helm", "template", "nktp", "../../nktp", "--show-only", "templates/dependency-inventory.yaml")
	_, image, config := inventoryResources(t, rendered)
	requireCollectorImage(t.Context(), t, image)
	var transition atomic.Int64
	transition.Store(http.StatusOK)
	api := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := http.StatusOK
		body := `{"items":[{"metadata":{"uid":"fixture"}}]}`
		switch r.URL.Path {
		case "/absent":
			code = http.StatusNotFound
		case "/forbidden":
			code = http.StatusForbidden
		case "/failed":
			code = http.StatusServiceUnavailable
		case "/empty":
			body = `{"items":[ ]}`
		case "/malformed":
			body = `<html>proxy error</html>`
		case "/truncated":
			body = `{"items":[{"metadata":{"uid":"fixture"}}]`
		case "/invalid-item":
			body = `{"items":[{"metadata":{}}]}`
		case "/invalid-list":
			body = `{"items":{"0":{"metadata":{"uid":"fixture"}}}}`
		case "/apiservice-unavailable":
			body = `{"status":{"conditions":[{"type":"Available","status":"False"}]}}`
		case "/transition":
			code = int(transition.Load())
		case "/transport":
			connection, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = connection.Close()
			}
			return
		}
		if code != http.StatusOK {
			body = `{"kind":"Status","status":"Failure"}`
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	listener, err := net.Listen("tcp", "0.0.0.0:0")
	require.NoError(t, err)
	require.NoError(t, api.Listener.Close())
	api.Listener = listener
	api.Start()
	t.Cleanup(api.Close)
	endpoint := fmt.Sprintf("http://host.docker.internal:%d", listener.Addr().(*net.TCPAddr).Port)

	// Preserve the rendered receiver options and processing chain. Only transport,
	// cadence and destinations change for the local fixture; no cluster is needed.
	receiver := config["receivers"].(object)["http_check/dependencies"].(object)
	receiver["collection_interval"] = "1s"
	receiver["initial_delay"] = "1s"
	var listValidations, availabilityValidations any
	for _, target := range receiver["targets"].([]any) {
		target := target.(object)
		endpoint := target["endpoint"].(string)
		if strings.Contains(endpoint, "?limit=1") {
			listValidations = target["validations"]
		}
		if strings.HasSuffix(endpoint, "/apiservices/v1beta1.metrics.k8s.io") {
			availabilityValidations = target["validations"]
		}
	}
	require.NotEmpty(t, listValidations)
	require.NotEmpty(t, availabilityValidations)
	var targets []any
	for _, path := range []string{"present", "absent", "forbidden", "failed", "empty", "malformed", "truncated", "invalid-item", "invalid-list", "apiservice-unavailable", "transport", "transition"} {
		validations := listValidations
		if path == "apiservice-unavailable" {
			validations = availabilityValidations
		}
		targets = append(targets, object{
			"endpoint": endpoint + "/" + path, "timeout": "2s",
			"validations": validations,
		})
	}
	receiver["targets"] = targets
	config["receivers"] = object{
		"http_check/dependencies": receiver,
		"otlp":                    object{"protocols": object{"http": object{"endpoint": "0.0.0.0:4318"}}},
	}
	delete(config, "extensions")
	service := config["service"].(object)
	delete(service, "extensions")
	service["telemetry"] = object{"metrics": object{"level": "none"}}
	pipeline := service["pipelines"].(object)["metrics/dependencies"].(object)
	pipeline["exporters"] = []string{"otlp_http"}
	service["pipelines"] = object{
		"metrics/dependencies": pipeline,
		"metrics/ready":        object{"receivers": []string{"otlp"}, "exporters": []string{"otlp_http"}},
	}
	exporters, received := captureExports(t)
	config["exporters"] = exporters
	runCollector(t, image, config)

	check := func(payload object) map[string]map[string]string {
		result := map[string]map[string]string{}
		for _, resource := range payload["resourceMetrics"].([]any) {
			for _, scope := range resource.(object)["scopeMetrics"].([]any) {
				for _, entry := range scope.(object)["metrics"].([]any) {
					metric := entry.(object)
					name := metric["name"].(string)
					require.Contains(t, metric, "gauge", "inventory must export gauges, not counters")
					if name == "nktp.dependency.http_status" {
						require.Equal(t, "{status_code}", metric["unit"], "HTTP codes must not acquire a Prometheus ratio suffix")
					}
					for _, item := range metric["gauge"].(object)["dataPoints"].([]any) {
						point := item.(object)
						url := ""
						for _, attr := range point["attributes"].([]any) {
							a := attr.(object)
							require.NotEqual(t, "http.status_code", a["key"], "status changes must use the same series")
							if a["key"] == "http.url" {
								url = strings.TrimPrefix(a["value"].(object)["stringValue"].(string), endpoint+"/")
							}
						}
						if result[url] == nil {
							result[url] = map[string]string{}
						}
						require.NotContains(t, result[url], name, "exactly one sample per endpoint and metric")
						result[url][name] = point["asInt"].(string)
					}
				}
			}
		}
		return result
	}
	first := check(receiveTelemetry(t, received))
	for path, code := range map[string]string{
		"present": "200", "absent": "404", "forbidden": "403", "failed": "503",
		"empty": "200", "malformed": "200", "truncated": "200", "invalid-item": "200",
		"invalid-list": "200", "apiservice-unavailable": "200", "transport": "0", "transition": "200",
	} {
		require.Equal(t, code, first[path]["nktp.dependency.http_status"], path)
	}
	require.Equal(t, "1", first["present"]["nktp.dependency.match_passed"])
	require.Equal(t, "0", first["empty"]["nktp.dependency.match_passed"])
	for _, path := range []string{"malformed", "truncated", "invalid-item", "invalid-list"} {
		require.NotContains(t, first[path], "nktp.dependency.match_passed", path)
		require.Equal(t, "-1", first[path]["nktp.dependency.match_failed"], path)
	}
	require.Equal(t, "0", first["apiservice-unavailable"]["nktp.dependency.match_failed"])
	require.NotContains(t, first["transport"], "nktp.dependency.match_passed")
	transition.Store(http.StatusForbidden)
	for i := 0; i < 4; i++ {
		next := check(receiveTelemetry(t, received))
		if next["transition"]["nktp.dependency.http_status"] == "403" {
			require.Equal(t, "-1", next["transition"]["nktp.dependency.match_failed"])
			return
		}
	}
	t.Fatal("the next permission failure did not replace the previous successful status")
}

// TestDependencyInventorySelectors verifies that the API selectors discover the
// actual rendered dependencies, including names changed by Helm chart aliases.
func TestDependencyInventorySelectors(t *testing.T) {
	rendered := command(t, "helm", "template", "nktp", "../../nktp", "--set", "blackbox-exporter.enabled=true")
	resources, _, config := inventoryResources(t, rendered)
	targets := config["receivers"].(object)["http_check/dependencies"].(object)["targets"].([]any)
	require.NotEmpty(t, targets)
	found := map[string]bool{}
	for _, resource := range resources {
		kind := resource["kind"]
		if kind != "Deployment" && kind != "DaemonSet" {
			continue
		}
		meta := resource["metadata"].(object)
		name := meta["name"].(string)
		if !strings.HasPrefix(name, "nktp-ksm-") && name != "nktp-operator" && name != "nktp-node-exporter" && name != "nktp-blackbox-exporter" {
			continue
		}
		found[name] = true
		t.Run(name, func(t *testing.T) {
			objectLabels := labels.Set{}
			for key, val := range meta["labels"].(object) {
				objectLabels[key] = val.(string)
			}
			for _, target := range targets {
				endpoint, err := url.Parse(target.(object)["endpoint"].(string))
				require.NoError(t, err)
				if !strings.HasSuffix(endpoint.Path, "/"+strings.ToLower(kind.(string))+"s") {
					continue
				}
				selector, err := labels.Parse(endpoint.Query().Get("labelSelector"))
				require.NoError(t, err)
				if selector.Matches(objectLabels) {
					return
				}
			}
			t.Fatalf("no API inventory selector matches rendered labels %v", objectLabels)
		})
	}
	require.True(t, found["nktp-operator"])
	require.True(t, found["nktp-node-exporter"])
	require.True(t, found["nktp-blackbox-exporter"])
	require.True(t, found["nktp-ksm-pods"])
	require.True(t, found["nktp-ksm-workloads-0"])
}

// inventoryResources reads the dedicated inventory image and native config from the chart render.
func inventoryResources(t *testing.T, rendered []byte) (resources []object, image string, config object) {
	t.Helper()
	decoder := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(rendered), 4096)
	for {
		var resource object
		err := decoder.Decode(&resource)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		if len(resource) == 0 {
			continue
		}
		resources = append(resources, resource)
		if resource["metadata"].(object)["name"] != "nktp-dependency-inventory" {
			continue
		}
		switch resource["kind"] {
		case "ConfigMap":
			data := resource["data"].(object)["collector.yaml"].(string)
			require.NoError(t, syaml.Unmarshal([]byte(data), &config))
		case "Deployment":
			pod := resource["spec"].(object)["template"].(object)["spec"].(object)
			image = pod["containers"].([]any)[0].(object)["image"].(string)
		}
	}
	require.NotEmpty(t, config, "inventory ConfigMap")
	require.NotEmpty(t, image, "inventory Deployment image")
	return resources, image, config
}
