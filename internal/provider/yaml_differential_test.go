package provider

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cplieger/grelot/internal/yamlite"
	"go.yaml.in/yaml/v4"
)

// seen collects every file a test of this package loads.
var seen struct {
	sync.Mutex
	files [][]byte
}

// TestMain runs the tests, then decodes every file they loaded with both
// yamlite and go-yaml v4 and fails on any that the two read apart.
func TestMain(m *testing.M) {
	loaded = func(data []byte) {
		seen.Lock()
		defer seen.Unlock()
		seen.files = append(seen.files, slices.Clone(data))
	}
	code := m.Run()
	loaded = nil
	seen.Lock()
	files := seen.files
	seen.Unlock()
	for _, data := range files {
		if d := providerDiffer(data); d != "" {
			fmt.Fprintf(os.Stderr, "yamlite and go-yaml read a provider file a test loads apart: %s (%d bytes, %d lines)\n", d, len(data), bytes.Count(data, []byte("\n")))
			code = 1
		}
	}
	if code == 0 && flag.Lookup("test.run").Value.String() == "" && len(files) < 100 {
		fmt.Fprintf(os.Stderr, "the tests loaded %d provider files, want the package's test literals\n", len(files))
		code = 1
	}
	os.Exit(code)
}

// providerDiffer answers how the two decoders read a provider file apart:
// the values, and the keys present at the top and per door. A file
// yamlite refuses agrees with anything.
func providerDiffer(data []byte) string {
	root, err := yamlite.Parse(data)
	var lite Provider
	if err == nil {
		err = root.Decode(&lite)
	}
	if err != nil {
		return refusedOnlyBySubset(data, err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return "go-yaml refuses a file yamlite reads: " + err.Error()
	}
	var v4 Provider
	if len(doc.Content) > 0 {
		if err := doc.Decode(&v4); err != nil {
			return "go-yaml cannot decode a file yamlite decodes: " + err.Error()
		}
	}
	if !reflect.DeepEqual(lite, v4) {
		return "the decoded values differ"
	}
	var keys struct {
		Top   map[string]any   `yaml:",inline"`
		Doors []map[string]any `yaml:"doors"`
	}
	if err := yaml.Unmarshal(data, &keys); err != nil {
		return "go-yaml cannot read the keys: " + err.Error()
	}
	got := presence(root)
	want := rawKeys{top: map[string]bool{}}
	for k := range keys.Top {
		want.top[k] = true
	}
	if keys.Doors != nil {
		want.top["doors"] = true
	}
	for _, d := range keys.Doors {
		if d == nil {
			// A null door, which the typed decode leaves out.
			continue
		}
		k := map[string]bool{}
		for name := range d {
			k[name] = true
		}
		want.doors = append(want.doors, k)
	}
	if !reflect.DeepEqual(got.top, want.top) || !reflect.DeepEqual(got.doors, want.doors) {
		return "the keys present differ"
	}
	return ""
}

// subsetRefusals are the refusals of constructs the YAML subset leaves out
// on purpose, which go-yaml reads.
var subsetRefusals = []string{
	"anchor", "alias", "tag (!)", "merge key", "complex key", "keep chomping", "indentation indicator",
	"must end on its line", "must be a mapping of keys", "a tab", "control character", "carriage return", "plain value cannot start",
	"key cannot start", "directive",
}

// refusedOnlyBySubset answers "" when yamlite's refusal err is one the
// subset makes on purpose, or when go-yaml, reading the file strictly,
// refuses it too; else the difference.
func refusedOnlyBySubset(data []byte, err error) string {
	for _, r := range subsetRefusals {
		if strings.Contains(err.Error(), r) {
			return ""
		}
	}
	var v4 Provider
	if yaml.Load(data, &v4, yaml.WithKnownFields()) != nil {
		return ""
	}
	return "yamlite refuses a file go-yaml reads strictly: " + err.Error()
}

// The shipped files decode the same under both, keys included.
func TestYAML_shippedFilesMatchGoYAML(t *testing.T) {
	files, err := filepath.Glob("../../providers/*.yaml")
	if err != nil || len(files) < 8 {
		t.Fatalf("found %d shipped files (%v), want 8", len(files), err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		t.Run(filepath.Base(f), func(t *testing.T) {
			if _, err := yamlite.Parse(data); err != nil {
				t.Fatalf("yamlite refuses a shipped file: %v", err)
			}
			if d := providerDiffer(data); d != "" {
				t.Error(d)
			}
		})
	}
}
