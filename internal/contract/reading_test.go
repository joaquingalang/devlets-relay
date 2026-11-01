package contract

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"testing"
)

func TestFixturesParse(t *testing.T) {
	files, err := filepath.Glob("../../contract/fixtures/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixtures found: %v", err)
	}
	for _, f := range files {
		name := filepath.Base(f)
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			var r Reading
			if err := json.Unmarshal(raw, &r); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if r.V != 1 {
				t.Fatalf("v = %d", r.V)
			}
			if name == "unknown-tool.json" {
				return // carries fields this contract does not model
			}
			out, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			var want, got any
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(want, got) {
				t.Fatalf("round trip differs\nwant %v\ngot  %v", want, got)
			}
		})
	}
}

// TestSchemaIsValidJSON keeps the copied schema parseable and checks the
// relayVersion pattern against the fixture, since no other Go test loads it.
func TestSchemaIsValidJSON(t *testing.T) {
	raw, err := os.ReadFile("../../contract/relay-reading.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties struct {
			RelayVersion struct {
				Pattern string `json:"pattern"`
			} `json:"relayVersion"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("schema is not valid JSON: %v", err)
	}
	re, err := regexp.Compile(schema.Properties.RelayVersion.Pattern)
	if err != nil {
		t.Fatalf("relayVersion pattern: %v", err)
	}
	fix, err := os.ReadFile("../../contract/fixtures/relay-version.json")
	if err != nil {
		t.Fatal(err)
	}
	var r Reading
	if err := json.Unmarshal(fix, &r); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{r.RelayVersion, "1.2.3-rc.1"} {
		if !re.MatchString(v) {
			t.Errorf("%q does not match %q", v, re)
		}
	}
	for _, v := range []string{"v0.3.0", "0.3", "0.3.0.1"} {
		if re.MatchString(v) {
			t.Errorf("%q should not match", v)
		}
	}
}
