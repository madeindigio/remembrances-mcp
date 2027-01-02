package main

import (
	"context"
	"errors"
	"fmt"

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
// vectors of the store have.
type poolingPlan struct {
	state storage.PoolingState
	// want is what the configuration or the model files ask for, have what
	// the vectors were built with. A "" in want is another provider, or for
	// the code, the model of the text.
	want, have storage.Pooling
	// text and code tell which vectors differ.
	text, code bool
}

func (p poolingPlan) differs() bool { return p.text || p.code }

// serve is the pooling the server uses: the one of the vectors, if any.
func (p poolingPlan) serve() storage.Pooling {
	out := p.want
	if p.text {
		out.Text = p.have.Text
	}
	if p.code && p.want.Code != "" {
		out.Code = p.have.Code
	}
	return out
}

// planPooling reads the model files and the store. It writes nothing.
func planPooling(ctx context.Context, cfg *config.Config, st poolingStore) (poolingPlan, error) {
	var p poolingPlan
	var err error
	if p.want.Text, err = embedder.WantedGGUFPooling(cfg.GetGGUFModelPath(), cfg.GGUFPooling); err != nil {
		return p, err
	}
	ownCode := cfg.HasCodeSpecificEmbedder()
	codePath := ""
	if ownCode {
		codePath = cfg.GetCodeGGUFModelPath()
	}
	if p.want.Code, err = embedder.WantedGGUFPooling(codePath, cfg.CodeGGUFPooling); err != nil {
		return p, err
	}
	if p.state, err = st.ReadPooling(ctx); err != nil {
		return p, err
	}
	if p.want == (storage.Pooling{}) {
		return p, nil
	}
	hasText, hasCode, err := st.HasVectors(ctx)
	if err != nil {
		return p, err
	}
	p.have = p.state.Pooling
	// Versions before the record always used the mean.
	if p.have.Text == "" {
		p.have.Text = embedder.PoolingMean
	}
	if p.have.Code == "" {
		p.have.Code = embedder.PoolingMean
	}
	if ownCode {
		p.text = p.want.Text != "" && hasText && p.have.Text != p.want.Text
		p.code = p.want.Code != "" && hasCode && p.have.Code != p.want.Code
		return p, nil
	}
	// One model for both: its vectors change together.
	p.text = (hasText || hasCode) && p.have.Text != p.want.Text
	p.code = p.text
	return p, nil
}

// recorded is the record of a store whose vectors all have the pooling used.
func (p poolingPlan) recorded(used storage.Pooling) storage.PoolingState {
	if used.Code == "" {
		used.Code = used.Text
	}
	return storage.PoolingState{Pooling: used}
}

// notice is what the operator reads. It has no data of the store.
func (p poolingPlan) notice() string {
	say := func(what, have, want string) string {
		return fmt.Sprintf("the %s vectors were built with pooling %s and the GGUF model asks for %s", what, have, want)
	}
	msg := ""
	if p.text {
		msg = say("stored", p.have.Text, p.want.Text)
	}
	if p.code && p.want.Code != "" {
		if msg != "" {
			msg += "; "
		}
		msg += say("code", p.have.Code, p.want.Code)
	}
	return msg
}
