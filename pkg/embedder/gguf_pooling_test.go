package embedder

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// ggufFile writes the start of a GGUF file: metadata of every kind, then the
// pooling unless it is negative.
func ggufFile(t *testing.T, pooling int) string {
	t.Helper()
	var b bytes.Buffer
	put := func(vs ...interface{}) {
		for _, v := range vs {
			if s, ok := v.(string); ok {
				_ = binary.Write(&b, binary.LittleEndian, uint64(len(s)))
				b.WriteString(s)
				continue
			}
			_ = binary.Write(&b, binary.LittleEndian, v)
		}
	}
	b.WriteString("GGUF")
	n := uint64(5)
	if pooling >= 0 {
		n++
	}
	put(uint32(3), uint64(0), n)
	put("general.architecture", uint32(8), "bert")
	put("tokenizer.ggml.tokens", uint32(9), uint32(8), uint64(3), "a", "", "ccc")
	put("tokenizer.ggml.scores", uint32(9), uint32(6), uint64(2), float32(1), float32(2))
	put("bert.causal", uint32(7), uint8(0))
	put("general.size", uint32(10), uint64(7))
	if pooling >= 0 {
		put("bert.pooling_type", uint32(4), uint32(pooling))
	}
	p := filepath.Join(t.TempDir(), "m.gguf")
	if err := os.WriteFile(p, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestWantedGGUFPooling(t *testing.T) {
	for _, c := range []struct {
		declared   int
		configured string
		want       string
	}{{1, "", "mean"}, {2, "", "cls"}, {3, "", "last"}, {0, "", "mean"}, {4, "", "mean"}, {-1, "", "mean"}, {2, "mean", "mean"}, {1, " CLS ", "cls"}} {
		if got, err := WantedGGUFPooling(ggufFile(t, c.declared), c.configured); err != nil || got != c.want {
			t.Errorf("declared %d, configured %q: %q, want %q (%v)", c.declared, c.configured, got, c.want, err)
		}
	}
	if got, err := WantedGGUFPooling("", "cls"); err != nil || got != "" {
		t.Errorf("without a file: %q, %v", got, err)
	}
	if _, err := WantedGGUFPooling("", "max"); err == nil {
		t.Error("an unknown pooling was accepted")
	}
	whole, err := os.ReadFile(ggufFile(t, 2))
	if err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(t.TempDir(), "bad.gguf")
	for n := 0; n < len(whole); n++ { // cut anywhere: an error, never a guess
		if err := os.WriteFile(bad, whole[:n], 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := WantedGGUFPooling(bad, ""); err == nil {
			t.Fatalf("cut at %d of %d: %q without an error", n, len(whole), got)
		}
	}
}
