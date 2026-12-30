package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBuild(t *testing.T) {
	root, dist := t.TempDir(), t.TempDir()
	t.Chdir(root)
	manifest := []byte(" {\n  \"name\": \"fixture\", \"version\": \"1.0.0\", \"extensions\": {\"com.lumenlan.kite\": {\"protocol\": \"1.3\"}}\n}\n")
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
	if got.Name != "fixture" || got.Version != "1.0.0" || got.Protocol != "1.3" ||
		got.MinCore != "v0.53.0" || got.Source != "official" ||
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

// Kite refuses a protocol 1.3 package with tools that has no skills/<name>/SKILL.md.
func TestPackagesCarryTheGuide(t *testing.T) {
	raw, err := os.ReadFile("../../plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct{ Name, Version string }
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	// The real package recipe, with its output elsewhere and no compiling. It runs
	// twice, in two time zones and at two times, and must write the same bytes.
	pack := func(zone string) string {
		out := t.TempDir()
		command := exec.Command("make", "-C", "../..", "package", "CURDIR="+out, "GO=true")
		command.Env = append(os.Environ(), "TZ="+zone)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("make package: %v\n%s", err, output)
		}
		return filepath.Join(out, "dist")
	}
	first := pack("UTC")
	// A zip stores times in steps of two seconds.
	time.Sleep(2100 * time.Millisecond)
	second := pack("Asia/Shanghai")
	stamp := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	guide := "skills/" + manifest.Name + "/SKILL.md"
	for _, platform := range []string{"any", "darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64", "windows-amd64", "windows-arm64"} {
		name := manifest.Name + "-" + manifest.Version + "-" + platform + ".zip"
		body, err := os.ReadFile(filepath.Join(first, name))
		if err != nil {
			t.Fatal(err)
		}
		again, err := os.ReadFile(filepath.Join(second, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(body, again) {
			t.Errorf("%s: the two packages differ", platform)
		}
		archive, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range archive.File {
			if strings.HasPrefix(entry.Name, "./") || !entry.Modified.Equal(stamp) {
				t.Errorf("%s: entry %q modified %s", platform, entry.Name, entry.Modified.UTC())
			}
		}
		file, err := archive.Open(guide)
		if err != nil {
			t.Fatalf("%s: package has no %s: %v", platform, guide, err)
		}
		content, err := io.ReadAll(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(content), "---\nname: "+manifest.Name+"\ndescription: ") {
			t.Fatalf("%s: %s must be named after the plugin", platform, guide)
		}
	}
	// make reads these, not this process: open them so a cached result notices a change.
	for _, input := range []string{"../../Makefile", "../../" + guide} {
		if _, err := os.ReadFile(input); err != nil {
			t.Fatal(err)
		}
	}
}
