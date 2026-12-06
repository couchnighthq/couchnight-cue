package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/couchnighthq/couchnight-cue/internal/provider"
	// Every provider adapter registers itself so provider.New can build it.
	_ "github.com/couchnighthq/couchnight-cue/internal/provider/adapters"
)

// OptionsResponse answers GET /v1/admin/models in the live-options shape that
// CouchNight web's plugin settings form reads for a dropdown
// (couchnighthq/couchnight-web#10).
type OptionsResponse struct {
	Success bool `json:"success"`
	// Message is written by Cue and never repeats the provider's text, which
	// can echo the API key.
	Message string `json:"message"`
	// Options is sorted by model id and never null.
	Options []Option `json:"options"`
}

// Option is one model the provider lists. Value and Label are both the model
// id, such as "gemma4:26b".
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Messages for the model list.
const (
	msgListed      = "The provider lists %d chat models."
	msgEmpty       = "The provider lists no chat models. Type the model name instead."
	msgUnreachable = "Cue cannot reach the provider. Check the address in Cue's provider settings."
	msgTimeout     = "The provider did not answer within 8 seconds."
	msgKeyRefused  = "The provider refused the API key in Cue's provider settings."
	msgBadAddress  = "The provider address in Cue's provider settings is not an http or https URL."
	msgUnsupported = "Cue does not support this provider yet."
	msgListBroken  = "Cue could not read the provider's model list."
)

func (a *Handler) models(ctx context.Context, _ *pluginv1.HandleHTTPRequest) *pluginv1.HandleHTTPResponse {
	return jsonResponse(http.StatusOK, a.listModels(ctx))
}

// listModels asks the running provider for its chat models within
// listBudget. A failure gives Success false and Cue's own message.
func (a *Handler) listModels(ctx context.Context) OptionsResponse {
	ctx, cancel := context.WithTimeout(ctx, listBudget)
	defer cancel()

	out := OptionsResponse{Options: []Option{}}
	adapter, err := provider.New(a.holder.Settings(), a.client)
	if err != nil {
		out.Message = listFailure(ctx, err)
		return out
	}
	listed, err := adapter.ListModels(ctx)
	if err != nil {
		out.Message = listFailure(ctx, err)
		return out
	}

	ids := make([]string, 0, len(listed))
	for _, m := range listed {
		id := strings.TrimSpace(m.ID)
		if id != "" && isChatModel(id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		out.Options = append(out.Options, Option{Value: id, Label: id})
	}
	out.Success = true
	if len(out.Options) == 0 {
		out.Message = msgEmpty
	} else {
		out.Message = fmt.Sprintf(msgListed, len(out.Options))
	}
	return out
}

// listFailure words a failed model list. It never uses err's text.
func listFailure(ctx context.Context, err error) string {
	switch {
	case ctx.Err() != nil:
		return msgTimeout
	case errors.Is(err, provider.ErrUnsupportedProvider):
		return msgUnsupported
	case errors.Is(err, provider.ErrBadAddress):
		return msgBadAddress
	case errors.Is(err, provider.ErrKeyRefused):
		return msgKeyRefused
	case errors.Is(err, provider.ErrUnreachable):
		return msgUnreachable
	default:
		return msgListBroken
	}
}

// isChatModel reports whether a model id names a chat model, by the name
// rule Silo uses for providers whose list does not say (silo-server
// internal/ai/llm/models.go:147-165). Embedding, speech, image and safety
// models are not chat models.
func isChatModel(id string) bool {
	name := strings.ToLower(id)
	for _, part := range []string{
		"embed", "minilm", "bge-", "e5-", "nomic", // embedding models
		"whisper", "transcribe", // speech to text
		"tts", "dall-e", "image", "moderation", "realtime", "sora", "audio", "rerank", "guard", // other kinds
	} {
		if strings.Contains(name, part) {
			return false
		}
	}
	return true
}
