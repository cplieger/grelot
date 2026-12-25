package client

import (
	"flag"
	"fmt"
	"os"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/cplieger/grelot/v2/internal/yamlite"
	"go.yaml.in/yaml/v4"
)

// seen collects every config file a test of this package loads.
var seen struct {
	sync.Mutex
	files [][]byte
}

// TestMain runs the tests, then decodes every config file they loaded
// with both yamlite and go-yaml v4 and fails on any the two read apart.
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
		if d := configDiffer(data); d != "" {
			fmt.Fprintf(os.Stderr, "yamlite and go-yaml read a config file a test loads apart: %s (%d bytes)\n", d, len(data))
			code = 1
		}
	}
	if code == 0 && flag.Lookup("test.run").Value.String() == "" && len(files) < 20 {
		fmt.Fprintf(os.Stderr, "the tests loaded %d config files, want the package's test literals\n", len(files))
		code = 1
	}
	os.Exit(code)
}

// configDiffer answers how the two decoders read a config file apart; a
// file yamlite refuses agrees with anything.
func configDiffer(data []byte) string {
	root, err := yamlite.Parse(data)
	if err != nil {
		return ""
	}
	var lite Config
	if err := root.Decode(&lite); err != nil {
		return ""
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return "go-yaml refuses a file yamlite reads"
	}
	var v4 Config
	if len(doc.Content) > 0 {
		if err := doc.Decode(&v4); err != nil {
			return "go-yaml cannot decode a file yamlite decodes"
		}
	}
	if !reflect.DeepEqual(lite, v4) {
		return "the decoded values differ"
	}
	return ""
}
