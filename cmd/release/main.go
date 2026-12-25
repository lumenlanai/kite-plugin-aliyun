package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
)

const packageOrigin = "https://plugins.lumenlan.com/v1/packages"

var (
	namePattern    = regexp.MustCompile(`^[a-z][a-z0-9-]{1,39}$`)
	versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([-+][A-Za-z0-9][A-Za-z0-9.+-]*)?$`)
)

type release struct {
	Name           string     `json:"name"`
	Version        string     `json:"version"`
	Protocol       string     `json:"protocol"`
	MinCore        string     `json:"minCore"`
	Source         string     `json:"source"`
	ManifestSHA256 string     `json:"manifestSha256"`
	Artifacts      []artifact `json:"artifacts"`
}

type artifact struct {
	Platform string `json:"platform"`
	URL      string `json:"url"`
	SHA256   string `json:"sha256"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || args[0] != "build" {
		return errors.New("usage: release build -dist dist")
	}
	flags := flag.NewFlagSet("build", flag.ContinueOnError)
	dist := flags.String("dist", "dist", "directory containing the plugin ZIPs")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || *dist == "" {
		return errors.New("usage: release build -dist dist")
	}
	return build("plugin.json", *dist)
}

func build(manifestPath, dist string) error {
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return err
	}
	var manifest struct {
		Name       string `json:"name"`
		Version    string `json:"version"`
		Extensions struct {
			Kite struct {
				Protocol string `json:"protocol"`
			} `json:"com.lumenlan.kite"`
		} `json:"extensions"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return err
	}
	if !namePattern.MatchString(manifest.Name) || !versionPattern.MatchString(manifest.Version) ||
		manifest.Extensions.Kite.Protocol != "1.3" {
		return errors.New("plugin.json has an invalid name, version or protocol")
	}
	if tag, set := os.LookupEnv("RELEASE_TAG"); set && tag != "v"+manifest.Version {
		return fmt.Errorf("RELEASE_TAG %q does not match manifest version %s", tag, manifest.Version)
	}
	sum := sha256.Sum256(raw)
	metadata := release{
		Name: manifest.Name, Version: manifest.Version, Protocol: manifest.Extensions.Kite.Protocol,
		MinCore: "v0.53.0", Source: "official", ManifestSHA256: hex.EncodeToString(sum[:]),
	}
	platforms := []string{"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64", "windows-amd64", "windows-arm64", "any"}
	slices.Sort(platforms)
	for _, platform := range platforms {
		filename := fmt.Sprintf("%s-%s-%s.zip", manifest.Name, manifest.Version, platform)
		digest, err := fileSHA256(filepath.Join(dist, filename))
		if err != nil {
			return err
		}
		metadata.Artifacts = append(metadata.Artifacts, artifact{
			Platform: platform,
			URL:      fmt.Sprintf("%s/%s/%s/%s", packageOrigin, manifest.Name, manifest.Version, filename),
			SHA256:   digest,
		})
	}

	body, err := json.MarshalIndent(metadata, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dist, "plugin.json"), raw, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dist, "release.json"), append(body, '\n'), 0o644)
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", fmt.Errorf("hash %s: %w", path, err)
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}
