package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/madeindigio/remembrances-mcp/v2/internal/config"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/embedder"
)

// poolingStore is the part of the storage that knows how its vectors were
// pooled.
type poolingStore interface {
	ReadPooling(context.Context) (storage.PoolingState, error)
	WritePooling(context.Context, storage.PoolingState) error
	HasVectors(context.Context) (text, code bool, err error)
}

// codeGGUFPooling: the vectors of the store were pooled in another way than
// the GGUF model asks for. It is a notice and not a degraded state: in 500
// questions about code, CodeRankEmbed found the function among the first ten
// in 90.0% with the mean and in 91.4% with cls.
const codeGGUFPooling = "gguf-pooling-differs"

// errPoolingRebuilding: reembed started to change the pooling and did not end.
var errPoolingRebuilding = errors.New("gguf-pooling-incomplete: remembrances-mcp reembed did not finish; run it again")

// poolingPlan compares the pooling the GGUF models want with the one the
// vectors of the store have. The text and the code are always looked at
// separately, also when one model makes both.
type poolingPlan struct {
	state            storage.PoolingState
	hasText, hasCode bool
	shared           bool
	// want is what the configuration or the model files ask for, "" for
	// another provider. have is what the vectors were built with.
	want, have storage.Pooling
	// text and code tell which vectors reembed has to build again.
	text, code bool
}

func (p poolingPlan) differs() bool { return p.text || p.code }

// serve is the pooling the server uses: the one of the vectors, if any.
func (p poolingPlan) serve() storage.Pooling {
	out := p.want
	if out.Text != "" && p.hasText {
		out.Text = p.have.Text
	}
	if out.Code != "" && p.hasCode {
		out.Code = p.have.Code
	}
	// With one model, the kind without vectors follows the other one: the file
	// is loaded twice only when both have vectors and they differ.
	if p.shared && !p.hasCode {
		out.Code = out.Text
	} else if p.shared && !p.hasText {
		out.Text = out.Code
	}
	return out
}

// apply makes the embedders of this process use the pooling of the vectors.
func (p poolingPlan) apply(cfg *config.Config) {
	use := p.serve()
	cfg.GGUFPooling, cfg.CodeGGUFPooling = use.Text, use.Code
	if p.shared && use.Text != use.Code {
		cfg.CodeGGUFModelPath = cfg.GetGGUFModelPath()
	}
}

// planPooling reads the model files and the store. It writes nothing.
func planPooling(ctx context.Context, cfg *config.Config, st poolingStore) (poolingPlan, error) {
	p := poolingPlan{shared: !cfg.HasCodeSpecificEmbedder()}
	var err error
	if p.want.Text, err = embedder.WantedGGUFPooling(cfg.GetGGUFModelPath(), cfg.GGUFPooling); err != nil {
		return p, err
	}
	if p.shared {
		p.want.Code = p.want.Text
	} else if p.want.Code, err = embedder.WantedGGUFPooling(cfg.GetCodeGGUFModelPath(), cfg.CodeGGUFPooling); err != nil {
		return p, err
	}
	if p.state, err = st.ReadPooling(ctx); err != nil {
		return p, err
	}
	if p.want == (storage.Pooling{}) && !p.state.Recorded {
		return p, nil
	}
	if p.hasText, p.hasCode, err = st.HasVectors(ctx); err != nil {
		return p, err
	}
	// Versions before the record always used the mean.
	p.have = storage.Pooling{
		Text: cmp.Or(p.state.Text, embedder.PoolingMean),
		Code: cmp.Or(p.state.Code, embedder.PoolingMean),
	}
	p.text = p.want.Text != "" && p.hasText && p.have.Text != p.want.Text
	p.code = p.want.Code != "" && p.hasCode && p.have.Code != p.want.Code
	return p, nil
}

// record is the record after the server starts or reembed ends, when the kinds
// in newText and newCode have the pooling used. The vectors of the other kind
// keep what is known of them, whatever model is configured now.
func (p poolingPlan) record(used storage.Pooling, newText, newCode bool) storage.PoolingState {
	one := func(has, rebuilt bool, used, known, have string) string {
		switch {
		case !has || rebuilt:
			return used
		case known == "" && used != "":
			return have
		}
		return known
	}
	return storage.PoolingState{Recorded: true, Pooling: storage.Pooling{
		Text: one(p.hasText, newText, used.Text, p.state.Text, p.have.Text),
		Code: one(p.hasCode, newCode, used.Code, p.state.Code, p.have.Code),
	}}
}

// notice is what the operator reads, "" when there is nothing to say. It has
// no data of the store.
func (p poolingPlan) notice() string {
	var out []string
	say := func(what, have, want string) {
		out = append(out, fmt.Sprintf("the %s vectors were built with pooling %s and the GGUF model asks for %s", what, have, want))
	}
	if p.text {
		say("text", p.have.Text, p.want.Text)
	}
	if p.code {
		say("code", p.have.Code, p.want.Code)
	}
	if use := p.serve(); p.shared && use.Text != use.Code {
		out = append(out, "the GGUF model is loaded twice, because the text and the code vectors have different poolings")
	}
	return strings.Join(out, "; ")
}
