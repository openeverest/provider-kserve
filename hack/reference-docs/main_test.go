package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
)

func TestRender(t *testing.T) {
	var p provider
	if err := json.Unmarshal([]byte(`{
		"defaultVersion":"v1",
		"versions":[{"name":"v1","components":{"engine":"1"}}],
		"components":{"engine":{"type":"runtime","parametersSchema":{"openAPIV3Schema":{
			"type":"object","properties":{"size":{"type":"integer","description":"Size limit.","minimum":1}},"required":["size"]
		}}}},
		"componentTypes":{"runtime":{"versions":[{"version":"1","image":"example:1"}]}},
		"topologies":{"single":{"components":{"engine":{"optional":true}}}},
		"uiSchema":{"single":{"sections":{"basic":{"components":{"size":{"path":"spec.components.engine.parameters.size","validation":{"required":true}}}}}}}
	}`), &p); err != nil {
		t.Fatal(err)
	}
	p.Name = "test-provider"
	got, err := render(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# test-provider reference", "| `v1` | 1 (`example:1`) |", "| `single` | `engine` | runtime | yes |", "## Component engine (runtime)", "### `size`", "`integer` · required · minimum 1", "Size limit.", "UI setting: single required true"} {
		if !strings.Contains(string(got), want) {
			t.Errorf("missing %q", want)
		}
	}
	again, err := render(p)
	if err != nil || string(got) != string(again) {
		t.Fatal("render is not deterministic")
	}
}

func TestMissingDescriptionFails(t *testing.T) {
	p := provider{Components: map[string]component{"engine": {Parameters: &parameterSchema{
		OpenAPI: &apiextensionsv1.JSONSchemaProps{Properties: map[string]apiextensionsv1.JSONSchemaProps{
			"missing": {Type: "string"},
		}},
	}}}}
	_, err := render(p)
	if err == nil || !strings.Contains(err.Error(), "Component engine") || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestReferenceIsCurrent(t *testing.T) {
	root := filepath.Join("..", "..")
	out := filepath.Join(t.TempDir(), "reference.md")
	if err := run(filepath.Join(root, "definition/provider.yaml"), filepath.Join(root, "charts/provider-kserve/generated/provider-spec.yaml"), out); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join(root, "docs/reference.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatal("docs/reference.md is stale; run make generate")
	}
}
