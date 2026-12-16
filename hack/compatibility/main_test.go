package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRepositoryMatchesCompatibilityMatrix(t *testing.T) {
	root := filepath.Join("..", "..")
	matrix, err := loadMatrix(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRepository(root, matrix); err != nil {
		t.Fatal(err)
	}
}

func TestCompatibilityDocumentIsCurrent(t *testing.T) {
	root := filepath.Join("..", "..")
	matrix, err := loadMatrix(root)
	if err != nil {
		t.Fatal(err)
	}
	want := renderMarkdown(matrix)
	got, err := os.ReadFile(filepath.Join(root, "docs", "compatibility.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatal("docs/compatibility.md is stale; run make generate")
	}
}
