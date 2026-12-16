package omp

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type goldenReference struct {
	Generator       string `json:"generator"`
	Reference       string `json:"reference"`
	ReferenceSHA256 string `json:"reference_sha256"`
}

type goldenStep struct {
	Name         string   `json:"name"`
	Operation    string   `json:"operation"`
	Input        string   `json:"input"`
	Expected     string   `json:"expected"`
	Keys         []string `json:"keys"`
	Filled       bool     `json:"filled"`
	Count        int      `json:"count"`
	Device       string   `json:"device"`
	Scope        string   `json:"scope"`
	Beta         []string `json:"beta"`
	ExpectedBeta string   `json:"expected_beta"`
}

func readGolden(t *testing.T, name string, target any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatal(err)
	}
	var meta goldenReference
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatal(err)
	}
	digest, err := hex.DecodeString(meta.ReferenceSHA256)
	if err != nil || len(digest) != 32 || meta.Generator == "" || meta.Reference == "" {
		t.Fatal("golden provenance is incomplete")
	}
}

func goldenBody(t *testing.T, text string) *value {
	t.Helper()
	body, err := parseJSON([]byte(text), false)
	if err != nil {
		t.Fatalf("invalid golden input: %v", err)
	}
	return body
}

func goldenEqualJSON(t *testing.T, got []byte, want string) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		t.Fatalf("actual JSON: %v: %q", err, got)
	}
	if err := json.Unmarshal([]byte(want), &b); err != nil {
		t.Fatalf("reference JSON: %v", err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("JSON differs\ngot: %s\nwant: %s", got, want)
	}
}

func TestPythonRequestGoldens(t *testing.T) {
	const salt = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	previous := newSessionID
	newSessionID = func() string { return "0bad5eed-0000-4000-8000-000000000001" }
	defer func() { newSessionID = previous }()
	for _, name := range []string{"python-requests-axon.json", "python-requests-sub2.json"} {
		var fixture struct {
			goldenReference
			Salt  string       `json:"salt"`
			Steps []goldenStep `json:"steps"`
		}
		readGolden(t, name, &fixture)
		if fixture.Salt != salt {
			t.Fatalf("%s: unexpected salt", name)
		}
		for _, step := range fixture.Steps {
			t.Run(name+"/"+step.Name, func(t *testing.T) {
				body := goldenBody(t, step.Input)
				switch step.Operation {
				case "rename":
					if got := renameOut(body); got != step.Count {
						t.Fatalf("renamed %d tools, want %d", got, step.Count)
					}
				case "filler":
					if got := addFiller(body); got != step.Filled {
						t.Fatalf("filled=%t, want %t", got, step.Filled)
					}
				case "metadata":
					device, scope := fixMetadata(body, []byte(salt), step.Keys)
					if device != step.Device || scope != step.Scope {
						t.Fatalf("metadata identity (%s,%s), want (%s,%s)", device, scope, step.Device, step.Scope)
					}
				case "beta", "combined":
					// Both went through the bridge's do_POST: the same rename,
					// filler and metadata sequence prepareMessages runs.
					renameOut(body)
					addFiller(body)
					fixMetadata(body, []byte(salt), step.Keys)
					h := make(http.Header)
					for _, line := range step.Beta {
						h.Add("Anthropic-Beta", line)
					}
					mergeBeta(h)
					if got := h.Get("Anthropic-Beta"); got != step.ExpectedBeta {
						t.Fatalf("beta=%q, want %q", got, step.ExpectedBeta)
					}
				default:
					t.Fatalf("unknown golden operation %q", step.Operation)
				}
				goldenEqualJSON(t, encodeJSON(body), step.Expected)
			})
		}
	}
}

func normalizeSSE(data []byte) string {
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		var value any
		if json.Unmarshal([]byte(payload), &value) == nil {
			encoded, _ := json.Marshal(value)
			lines[i] = "data: " + string(encoded)
		}
	}
	return strings.Join(lines, "\n")
}

type goldenReply struct {
	Name, Input, Expected string
	Valid                 bool
}
type goldenReplies struct {
	goldenReference
	Replies []goldenReply                            `json:"replies"`
	Streams []struct{ Name, Input, Expected string } `json:"streams"`
}

func TestPythonReplyGoldens(t *testing.T) {
	for _, name := range []string{"python-replies-axon.json", "python-replies-sub2.json"} {
		var fixture goldenReplies
		readGolden(t, name, &fixture)
		for _, item := range fixture.Replies {
			t.Run(name+"/reply/"+item.Name, func(t *testing.T) {
				got, changed := rewriteJSON([]byte(item.Input))
				if !item.Valid {
					if changed || string(got) != item.Expected {
						t.Fatalf("invalid reply changed: %q", got)
					}
					return
				}
				goldenEqualJSON(t, got, item.Expected)
			})
		}
		for _, item := range fixture.Streams {
			t.Run(name+"/stream/"+item.Name, func(t *testing.T) {
				var out bytes.Buffer
				rewriter := newSSERewriter(&out)
				input := []byte(item.Input)
				for len(input) > 0 {
					n := 7
					if len(input) < n {
						n = len(input)
					}
					if err := rewriter.feed(input[:n]); err != nil {
						t.Fatal(err)
					}
					input = input[n:]
				}
				if err := rewriter.finish(); err != nil {
					t.Fatal(err)
				}
				if got, want := normalizeSSE(out.Bytes()), normalizeSSE([]byte(item.Expected)); got != want {
					t.Fatalf("SSE differs\ngot: %s\nwant: %s", got, want)
				}
			})
		}
	}
}

