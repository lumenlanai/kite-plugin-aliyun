package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBuild(t *testing.T) {
	root, dist := t.TempDir(), t.TempDir()
	t.Chdir(root)
	manifest := []byte(" {\n  \"name\": \"fixture\", \"version\": \"1.0.0\", \"extensions\": {\"com.lumenlan.kite\": {\"protocol\": \"1.1\"}}\n}\n")
	if err := os.WriteFile("plugin.json", manifest, 0o644); err != nil {
		t.Fatal(err)
	}
	wantPlatforms := []string{"any", "darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64", "windows-amd64", "windows-arm64"}
	for _, platform := range wantPlatforms {
		filename := filepath.Join(dist, "fixture-1.0.0-"+platform+".zip")
		if err := os.WriteFile(filename, []byte("zip fixture "+platform), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("RELEASE_TAG", "v1.0.0")
	if err := run([]string{"build", "-dist", dist}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dist, "release.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Name           string `json:"name"`
		Version        string `json:"version"`
		Protocol       string `json:"protocol"`
		MinCore        string `json:"minCore"`
		Source         string `json:"source"`
		ManifestSHA256 string `json:"manifestSha256"`
		Artifacts      []struct {
			Platform string `json:"platform"`
			URL      string `json:"url"`
			SHA256   string `json:"sha256"`
		} `json:"artifacts"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Name != "fixture" || got.Version != "1.0.0" || got.Protocol != "1.1" ||
		got.MinCore != "v0.51.0" || got.Source != "official" ||
		got.ManifestSHA256 != fmt.Sprintf("%x", sha256.Sum256(manifest)) {
		t.Fatalf("unexpected release metadata: %s", raw)
	}
	var platforms []string
	for _, artifact := range got.Artifacts {
		platforms = append(platforms, artifact.Platform)
		want := "https://plugins.lumenlan.com/v1/packages/fixture/1.0.0/fixture-1.0.0-" + artifact.Platform + ".zip"
		if artifact.URL != want || artifact.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte("zip fixture "+artifact.Platform))) {
			t.Errorf("unexpected artifact: %+v", artifact)
		}
	}
	if !slices.Equal(platforms, wantPlatforms) {
		t.Fatalf("platforms = %v, want %v", platforms, wantPlatforms)
	}
	copied, err := os.ReadFile(filepath.Join(dist, "plugin.json"))
	if err != nil || !bytes.Equal(copied, manifest) {
		t.Fatalf("manifest was not copied byte-for-byte: %v", err)
	}

	t.Setenv("RELEASE_TAG", "v2.0.0")
	if err := run([]string{"build", "-dist", dist}); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("mismatched tag was accepted: %v", err)
	}
}
