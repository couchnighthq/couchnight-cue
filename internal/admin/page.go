package admin

import (
	"bytes"
	"context"
	_ "embed"
	"html/template"
	"log/slog"
	"net/http"
	"slices"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/couchnighthq/couchnight-cue/internal/check"
)

//go:embed page.html
var pageHTML string

// pageTemplate is the model page. html/template escapes every value it
// inserts, so a saved model name cannot add markup or script to the page.
var pageTemplate = template.Must(template.New("page").Parse(pageHTML))

// saveFailureText holds the line the page shows when a save fails, by the
// HTTP status of the answer; 0 means no answer arrived. 400 covers
// bad_body, model_required and model_too_long. Silo itself answers 401 when
// the page's five-minute sign-in cookie has run out, before Cue sees the
// request. Any other status uses the line for 0.
var saveFailureText = map[int]string{
	400: "Type a model name of 1 to 200 characters.",
	401: "Your sign-in on this page ran out. Open it again from the admin menu.",
	403: "Only an admin can change Cue's model.",
	502: "Silo did not save the model. Try again.",
	0:   "Silo did not save the model. Try again.",
}

// checkLabels are the names the page gives the four checks.
var checkLabels = map[string]string{
	check.NameAddress:  "Reachable",
	check.NameAPIKey:   "Key accepted",
	check.NameModel:    "Model present",
	check.NameToolCall: "Model calls a tool",
}

// pageOption is one model in the dropdown.
type pageOption struct {
	ID       string
	Selected bool
	// Unlisted marks the saved model when the provider does not list it.
	Unlisted bool
}

type pageFailure struct {
	Status int
	Text   string
}

type pageData struct {
	Saved string
	// ShowList is true when the provider listed at least one chat model;
	// otherwise the page shows a text field holding the saved model.
	ShowList bool
	Options  []pageOption
	Message  string
	Failures []pageFailure
	Labels   map[string]string
}

// page answers GET /admin/model/.
func (a *Handler) page(ctx context.Context, _ *pluginv1.HandleHTTPRequest) *pluginv1.HandleHTTPResponse {
	var buf bytes.Buffer
	if err := pageTemplate.Execute(&buf, a.pageData(ctx)); err != nil {
		slog.ErrorContext(ctx, "rendering the model page failed", "error", err)
		return jsonError(http.StatusInternalServerError, "page_failed")
	}
	return &pluginv1.HandleHTTPResponse{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-store"},
		Body:       buf.Bytes(),
	}
}

func (a *Handler) pageData(ctx context.Context) pageData {
	saved := a.holder.Model()
	list := a.listModels(ctx)
	data := pageData{
		Saved:    saved,
		ShowList: list.Success && len(list.Models) > 0,
		Message:  list.Message,
		Labels:   checkLabels,
	}
	if data.ShowList {
		listed := false
		for _, m := range list.Models {
			listed = listed || m.ID == saved
			data.Options = append(data.Options, pageOption{ID: m.ID, Selected: m.ID == saved})
		}
		// A saved model the provider does not list stays first and selected,
		// so pressing Save never changes the model by accident.
		if !listed {
			data.Options = slices.Insert(data.Options, 0, pageOption{ID: saved, Selected: true, Unlisted: true})
		}
	}
	for _, status := range []int{400, 401, 403, 502, 0} {
		data.Failures = append(data.Failures, pageFailure{Status: status, Text: saveFailureText[status]})
	}
	return data
}
