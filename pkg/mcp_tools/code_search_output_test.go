package mcp_tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ThinkInAIXYZ/go-mcp/protocol"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// codeStub answers every code query with one class that has one method.
type codeStub struct{ storage.Storage }

func stubSymbol(id, name string, t treesitter.SymbolType) storage.CodeSymbol {
	s := storage.CodeSymbol{}
	s.ID, s.Name, s.NamePath, s.SymbolType, s.Language = id, name, name, t, treesitter.LanguageGo
	return s
}

func (codeStub) FindSymbolsByFile(context.Context, string, string) ([]storage.CodeSymbol, error) {
	return []storage.CodeSymbol{stubSymbol("a", "Server", treesitter.SymbolTypeClass)}, nil
}

func (codeStub) GetCodeFile(context.Context, string, string) (*storage.CodeFile, error) {
	f := &storage.CodeFile{}
	f.Language = treesitter.LanguageGo
	return f, nil
}

func (codeStub) FindChildSymbols(_ context.Context, _, parent string) ([]storage.CodeSymbol, error) {
	if parent != "a" {
		return nil, nil
	}
	return []storage.CodeSymbol{stubSymbol("b", "Start", treesitter.SymbolTypeMethod)}, nil
}

func (codeStub) SearchSymbolsBySimilarity(context.Context, string, []float32, []treesitter.SymbolType, int) ([]storage.CodeSymbolSearchResult, error) {
	r := storage.CodeSymbolSearchResult{Similarity: 0.5}
	s := stubSymbol("a", "Server", treesitter.SymbolTypeClass)
	r.Symbol = &s
	return []storage.CodeSymbolSearchResult{r}, nil
}

type stubQueryEmbedder struct{}

func (stubQueryEmbedder) EmbedQuery(context.Context, string) ([]float32, error) {
	return []float32{1}, nil
}

// The TOON encoder takes no named string type, such as treesitter.Language, so
// a handler that passes one on answers with an error as soon as it finds something.
func TestCodeSearchToolsAnswerWhatTheyFind(t *testing.T) {
	cs := NewCodeSearchToolManager(codeStub{}, stubQueryEmbedder{})
	for name, c := range map[string]struct {
		handler func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)
		input   any
		want    []string
	}{
		"semantic": {cs.codeSearchSymbolsSemanticHandler, CodeSearchSymbolsSemanticInput{ProjectID: "p", Query: "q"}, []string{"Server", "class", "go"}},
		"overview": {cs.codeGetSymbolsOverviewHandler, CodeGetSymbolsOverviewInput{ProjectID: "p", RelativePath: "a.go"}, []string{"Server", "class", "go"}},
	} {
		raw, err := json.Marshal(c.input)
		if err != nil {
			t.Fatal(err)
		}
		res, err := c.handler(context.Background(), &protocol.CallToolRequest{RawArguments: raw})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		text := res.Content[0].(*protocol.TextContent).Text
		wantText(t, name, text, c.want)
	}

	children, err := cs.getSymbolChildren(context.Background(), codeStub{}, "p", "a", 1, false)
	if err != nil {
		t.Fatal(err)
	}
	wantText(t, "children", MarshalTOON(map[string]any{"children": children}), []string{"Start", "method"})
}

func wantText(t *testing.T, name, text string, want []string) {
	t.Helper()
	if strings.HasPrefix(text, "error:") {
		t.Errorf("%s: %s", name, text)
	}
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("%s: %q is not in %q", name, w, text)
		}
	}
}

// A named type that a handler forgets to convert reads as its plain value, and
// the numbers beside it are not changed.
func TestMarshalTOONTakesNamedTypes(t *testing.T) {
	type count int
	rows := func(lang, n any) map[string]any {
		return map[string]any{"rows": []map[string]any{{"language": lang, "n": n, "id": int64(9007199254740993), "score": 0.25, "ok": true, "none": nil}}}
	}
	want := MarshalTOON(rows("go", 3))
	if got := MarshalTOON(rows(treesitter.LanguageGo, count(3))); got != want || strings.HasPrefix(got, "error:") {
		t.Errorf("got %q, want %q", got, want)
	}
}
