package k8s_test

import (
	"strings"
	"testing"

	"hiops/internal/delivery/k8s"
)

func TestManifestRenderParameterErrors(t *testing.T) {
	// The preview already reports whitespace-only values as missing.
	// Planning and execution must reject the same set before YAML parsing.
	template := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: label}\ndata:\n  a: '${TITLE}'\n  b: '${A}'\n  c: '${TITLE}'\n"
	params := map[string]string{"TITLE": " \t ", "A": ""}
	if _, err := k8s.RenderManifests([]byte(template), k8s.RenderOptions{Params: params}); err == nil || !strings.Contains(err.Error(), "A、TITLE") || strings.Count(err.Error(), "TITLE") != 1 {
		t.Error("expected unique sorted missing parameter names")
	}
	params["TITLE"] = "  中文  "
	params["A"] = "0"
	first, err := k8s.RenderManifests([]byte(template), k8s.RenderOptions{Params: params})
	if err != nil || len(first.Docs) != 1 {
		t.Fatalf("valid values rejected: %v", err)
	}
	data, ok := first.Docs[0]["data"].(map[string]any)
	if !ok || data["a"] != "  中文  " || data["b"] != "0" || data["c"] != data["a"] {
		t.Fatal("render changed a valid value")
	}
	// Error text is persisted in plan issues and execution records. Avoid
	// copying a parsed resource kind or a YAML diagnostic back into it.
	for _, source := range []string{
		"apiVersion: v1\nkind: ${KIND}\nmetadata: {name: label}\n",
		"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: label}\ndata: {text: '${KIND}' broken}\n",
	} {
		value := "private-sample-text"
		_, err := k8s.RenderManifests([]byte(source), k8s.RenderOptions{Params: map[string]string{"KIND": value}})
		if err == nil || strings.Contains(err.Error(), value) || !strings.Contains(err.Error(), "参数") {
			t.Error("render error must explain the parameter substitution without including the value")
		}
	}
}
