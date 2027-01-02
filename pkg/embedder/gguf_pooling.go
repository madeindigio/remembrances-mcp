package embedder

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/madeindigio/remembrances-mcp/v2/internal/llama"
)

// The ways a GGUF model turns the vectors of its tokens into the one of the
// text. A model is trained for one of them and gives worse vectors with
// another: nomic-embed-text wants the mean, bge-m3 and CodeRankEmbed the
// first token (cls).
const (
	PoolingMean = "mean"
	PoolingCLS  = "cls"
	PoolingLast = "last"
)

var ggufPoolings = map[string]llama.PoolingType{
	"":          llama.PoolingMean,
	PoolingMean: llama.PoolingMean,
	PoolingCLS:  llama.PoolingCLS,
	PoolingLast: llama.PoolingLast,
}

// WantedGGUFPooling returns the pooling to use with the model file at path:
// the configured one, or else what the file declares, or else the mean. It is
// "" without a file. A store that has vectors keeps the pooling they were
// built with until reembed, whatever this says.
func WantedGGUFPooling(path, configured string) (string, error) {
	configured = strings.ToLower(strings.TrimSpace(configured))
	if _, ok := ggufPoolings[configured]; !ok {
		return "", fmt.Errorf("unknown GGUF pooling %q: use mean, cls or last", configured)
	}
	if path == "" || configured != "" {
		if path == "" {
			return "", nil
		}
		return configured, nil
	}
	declared, err := declaredGGUFPooling(path)
	if err != nil {
		return "", fmt.Errorf("read the pooling of the GGUF model: %w", err)
	}
	if declared == "" {
		return PoolingMean, nil
	}
	return declared, nil
}

// declaredGGUFPooling reads <architecture>.pooling_type from the metadata of a
// GGUF file. It is "" when the file has none, or one that does not give a
// vector per text.
func declaredGGUFPooling(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	r := &ggufReader{r: bufio.NewReaderSize(f, 1<<20)}
	if string(r.bytes(4)) != "GGUF" {
		return "", errors.Join(errors.New("not a GGUF file"), r.err)
	}
	if v := r.u32(); r.err == nil && v < 2 {
		return "", fmt.Errorf("GGUF version %d is not supported", v)
	}
	r.u64() // tensors
	for n := r.u64(); n > 0 && r.err == nil; n-- {
		key := r.str()
		typ := r.u32()
		if strings.HasSuffix(key, ".pooling_type") && typ == ggufUint32 {
			switch r.u32() {
			case 1:
				return PoolingMean, r.err
			case 2:
				return PoolingCLS, r.err
			case 3:
				return PoolingLast, r.err
			}
			return "", r.err
		}
		r.skip(typ)
	}
	return "", r.err
}

// Value types of the GGUF metadata.
const (
	ggufUint32 = 4
	ggufString = 8
	ggufArray  = 9
)

var ggufSizes = map[uint32]uint64{0: 1, 1: 1, 2: 2, 3: 2, 4: 4, 5: 4, 6: 4, 7: 1, 10: 8, 11: 8, 12: 8}

// ggufReader reads little-endian values and keeps the first error.
type ggufReader struct {
	r   *bufio.Reader
	err error
}

func (g *ggufReader) bytes(n int) []byte {
	b := make([]byte, n)
	if g.err == nil {
		_, g.err = io.ReadFull(g.r, b)
	}
	return b
}

func (g *ggufReader) u32() uint32 { return binary.LittleEndian.Uint32(g.bytes(4)) }
func (g *ggufReader) u64() uint64 { return binary.LittleEndian.Uint64(g.bytes(8)) }

func (g *ggufReader) str() string {
	n := g.u64()
	if g.err == nil && n > 1<<16 {
		g.err = fmt.Errorf("a metadata key of %d bytes", n)
	}
	if g.err != nil {
		return ""
	}
	return string(g.bytes(int(n)))
}

func (g *ggufReader) discard(n uint64) {
	if g.err == nil && n > 1<<32 {
		g.err = fmt.Errorf("a metadata value of %d bytes", n)
	}
	for n > 0 && g.err == nil {
		step := n
		if step > 1<<30 {
			step = 1 << 30
		}
		_, g.err = g.r.Discard(int(step))
		n -= step
	}
}

func (g *ggufReader) skip(typ uint32) {
	if size, ok := ggufSizes[typ]; ok {
		g.discard(size)
		return
	}
	switch typ {
	case ggufString:
		g.discard(g.u64())
	case ggufArray:
		item, n := g.u32(), g.u64()
		if size, ok := ggufSizes[item]; ok {
			if n > 1<<32 {
				n = 1 << 33 // refused by discard
			}
			g.discard(size * n)
			return
		}
		if item != ggufString {
			g.err = errors.Join(g.err, fmt.Errorf("metadata array of type %d", item))
		}
		for ; n > 0 && g.err == nil; n-- {
			g.discard(g.u64())
		}
	default:
		g.err = errors.Join(g.err, fmt.Errorf("metadata of type %d", typ))
	}
}
