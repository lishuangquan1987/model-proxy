package jsonc

import (
	"encoding/json"
	"strings"
	"testing"
)

func mustStrip(t *testing.T, in []byte) []byte {
	t.Helper()
	out, err := Strip(in)
	if err != nil {
		t.Fatalf("Strip(%q): %v", in, err)
	}
	return out
}

func TestStripCommentsAndTrailingCommas(t *testing.T) {
	in := []byte("\uFEFF{\n  // line comment \"not a string\"\n  \"url\": \"https://example.com/a//b\", // tail\n  /* block\n     comment */\n  \"escaped\": \"quote \\\" // still string\",\n  \"list\": [1, /* inline */ 2,],\n}\n")
	var got map[string]any
	if err := json.Unmarshal(mustStrip(t, in), &got); err != nil {
		t.Fatalf("decode stripped JSONC: %v\n%s", err, mustStrip(t, in))
	}
	if got["url"] != "https://example.com/a//b" || got["escaped"] != `quote " // still string` {
		t.Fatalf("string contents altered: %#v", got)
	}
	list, ok := got["list"].([]any)
	if !ok || len(list) != 2 || list[0].(float64) != 1 || list[1].(float64) != 2 {
		t.Fatalf("list = %#v", got["list"])
	}
}

func TestStripLeavesPlainJSONEquivalent(t *testing.T) {
	in := []byte(`{"a":[1,2,3],"b":{"c":"d"}}`)
	out := mustStrip(t, in)
	var a, b any
	if err := json.Unmarshal(in, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, &b); err != nil {
		t.Fatalf("plain JSON after Strip: %v (%s)", err, out)
	}
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if string(ja) != string(jb) {
		t.Fatalf("plain JSON semantic change: %s -> %s", ja, jb)
	}
}

func TestStripLineCommentAtEOFAndEmpty(t *testing.T) {
	if got := string(mustStrip(t, []byte(`{"a":1} // trailing`))); got != `{"a":1} ` {
		t.Fatalf("line comment at EOF = %q", got)
	}
	if got := string(mustStrip(t, nil)); got != "" {
		t.Fatalf("nil input = %q", got)
	}
}

func TestStripLineCommentTerminatedByCarriageReturn(t *testing.T) {
	for _, in := range []string{"//c\r{\"a\":1}", "{\r\n\"a\":1, //c\r\"b\":2\r\n}"} {
		out := mustStrip(t, []byte(in))
		var got map[string]any
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("Strip(%q) = %q, decode: %v", in, out, err)
		}
		if in == "//c\r{\"a\":1}" && got["a"].(float64) != 1 {
			t.Fatalf("CR-terminated comment swallowed following content: %q -> %#v", out, got)
		}
		if in != "//c\r{\"a\":1}" && (got["a"].(float64) != 1 || got["b"].(float64) != 2) {
			t.Fatalf("CRLF comment swallowed following field: %q -> %#v", out, got)
		}
	}
}

func TestStripRejectsUnterminatedBlockComment(t *testing.T) {
	for _, in := range []string{`{"a":1} /* trailing`, `/*`, `{"a":1} /*/`} {
		out, err := Strip([]byte(in))
		if err == nil || !strings.Contains(err.Error(), "unterminated block comment") {
			t.Fatalf("Strip(%q) = %q, %v; want unterminated block comment error", in, out, err)
		}
	}
}

func TestStripKeepsTokenBoundaryAroundBlockComments(t *testing.T) {
	// Removing the comment without whitespace would turn invalid JSONC into the valid number 12.
	out := mustStrip(t, []byte(`[1/*x*/2]`))
	if string(out) != `[1 2]` {
		t.Fatalf("adjacent tokens not separated: %q", out)
	}
	var decoded any
	if err := json.Unmarshal(out, &decoded); err == nil {
		t.Fatalf("invalid JSONC became valid JSON: %q -> %#v", out, decoded)
	}
	// A comment between a value and the closing brace remains valid.
	var obj map[string]any
	if err := json.Unmarshal(mustStrip(t, []byte(`{"a":1/*x*/}`)), &obj); err != nil || obj["a"].(float64) != 1 {
		t.Fatalf("block comment before brace: %#v, %v", obj, err)
	}
}
