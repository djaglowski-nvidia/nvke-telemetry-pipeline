// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/yaml"
)

// TestNamespaceLabeling executes the rendered hook against a fake API to verify
// that correct labels preserve ownership, conflicting labels prevent writes,
// and API failures propagate.
func TestNamespaceLabeling(t *testing.T) {
	rendered := command(t, "helm", "template", "nktp", "../../nktp", "--namespace", "telemetry",
		"--show-only", "templates/namespace-labeling.yaml")
	decoder := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(rendered), 4096)
	var job batchv1.Job
	for {
		var resource unstructured.Unstructured
		err := decoder.Decode(&resource)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		if resource.GetKind() == "Job" {
			require.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(resource.Object, &job))
		}
	}
	require.Len(t, job.Spec.Template.Spec.Containers, 1)
	container := job.Spec.Template.Spec.Containers[0]
	for _, tc := range []struct {
		name, label          string
		getError, patchError bool
		conflict             bool
	}{
		{name: "already privileged", label: "privileged"},
		{name: "missing label"},
		{name: "restricted label", label: "restricted", conflict: true},
		{name: "baseline label", label: "baseline", conflict: true},
		{name: "read failure", getError: true},
		{name: "patch failure", patchError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var namespaceRead atomic.Bool
			patches := make(chan map[string]any, 1)
			namespace := map[string]any{
				"apiVersion": "v1", "kind": "Namespace",
				"metadata": map[string]any{"name": "telemetry", "resourceVersion": "1",
					"labels": map[string]string{}},
			}
			if tc.label != "" {
				namespace["metadata"].(map[string]any)["labels"] = map[string]string{
					"pod-security.kubernetes.io/enforce": tc.label,
				}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api":
					_, _ = io.WriteString(w, `{"kind":"APIVersions","apiVersion":"v1","versions":["v1"]}`)
				case "/apis":
					_, _ = io.WriteString(w, `{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`)
				case "/api/v1":
					_, _ = io.WriteString(w, `{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"v1","resources":[{"name":"namespaces","singularName":"namespace","namespaced":false,"kind":"Namespace","verbs":["get","patch"]}]}`)
				case "/api/v1/namespaces/telemetry":
					if r.Method == http.MethodGet {
						namespaceRead.Store(true)
					}
					if r.Method == http.MethodPatch {
						if manager := r.URL.Query().Get("fieldManager"); manager != "nktp-namespace-labeling" {
							t.Errorf("unexpected patch field manager: %q", manager)
						}
						var patch map[string]any
						if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
							t.Error(err)
						}
						patches <- patch
					}
					if (r.Method == http.MethodGet && tc.getError) || (r.Method == http.MethodPatch && tc.patchError) {
						w.WriteHeader(http.StatusForbidden)
						_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","message":"test access denied","code":403}`)
						return
					}
					_ = json.NewEncoder(w).Encode(namespace)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			dir := t.TempDir()
			config := filepath.Join(dir, "config")
			require.NoError(t, os.WriteFile(config, []byte("{}"), 0o600))
			args := append(append([]string{}, container.Args...), "--server="+server.URL,
				"--kubeconfig="+config, "--cache-dir="+dir)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, container.Command[0], args...)
			output, err := cmd.CombinedOutput()
			require.NoError(t, ctx.Err(), "kubectl must finish before its deadline: %s", output)
			require.True(t, namespaceRead.Load(), "kubectl must read the namespace from the API: %s", output)
			if tc.conflict {
				require.Error(t, err, "%s", output)
				require.Contains(t, string(output), "already has a value ("+tc.label+")")
				require.Contains(t, string(output), "--overwrite is false")
				require.Empty(t, patches, "a conflicting label must prevent patching")
				return
			}
			if tc.getError || tc.patchError {
				require.Error(t, err, "%s", output)
				require.Contains(t, string(output), "test access denied")
			} else {
				require.NoError(t, err, "%s", output)
			}
			if tc.getError {
				require.Empty(t, patches, "a failed read must prevent patching")
				return
			}
			select {
			case patch := <-patches:
				if tc.label == "privileged" {
					require.Empty(t, patch, "an empty patch preserves existing field ownership")
				} else {
					require.Equal(t, map[string]any{"metadata": map[string]any{"labels": map[string]any{
						"pod-security.kubernetes.io/enforce": "privileged",
					}}}, patch)
				}
			default:
				// Newer kubectl versions skip the PATCH request entirely for correct labels.
				require.Equal(t, "privileged", tc.label)
			}
		})
	}
}
