package ask

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// Cloud privacy. With a cloud provider and the cloud_private setting on
// (settings.Settings.PrivateCloud), a cloud model may see the ask, the
// earlier asks of the same conversation and each candidate's title details
// (media type, year, runtime, genres, rating, overview). It never sees the
// profile's memory (liked genres and genres to avoid), Cue's earlier replies
// or the titles it showed, Silo or TMDB ids, poster addresses, request
// states, or any For You or Watch Tonight candidate, because Silo builds
// both from what the profile watched. Cue only ever receives Silo's ids, so
// no user or profile name reaches the model either way.

// SettingsBinder is a Model that reads the provider settings itself (the
// model client does). WithSettings returns the same model fixed to one
// settings snapshot, so the ask flow decides privacy and the model picks
// its provider from the same read: a save between the two can never send
// an unfiltered request to a private cloud provider.
type SettingsBinder interface {
	WithSettings(s settings.Settings) Model
}

// CloudPrivateSkips are the step kinds the ask flow never asks for when the
// provider is cloud and cloud_private is on. Silo builds both from the
// profile's viewing history, Continue Watching and Next Up included.
var CloudPrivateSkips = []string{KindForYou, KindWatchTonight}

// privateModel wraps a Model for a cloud provider with cloud_private on.
type privateModel struct {
	inner Model
	// mem is the asking profile's memory, kept only to strip it from requests.
	mem profilestore.Memory
}

// Private wraps inner so that it never receives mem, the asking profile's
// memory, nor the earlier replies, ids and addresses listed above.
//
// Understand gets the earlier turns reduced to their ask text and an empty
// memory. Pick gets the filters without mem's genres (the candidates have
// already passed HardFilter with the merged list, so the model gains
// nothing from them) and candidates labelled "c1".."cN" in place of their
// ids, with TMDB id, poster address and request state cleared. Pick also
// drops every For You and Watch Tonight candidate itself: the ask flow
// leaves those steps out, but the owner can turn privacy on after an ask
// chose its steps. Picks are
// mapped back from the labels; a pick of any other value is dropped, and
// CheckPicks then tops the answer up.
func Private(inner Model, mem profilestore.Memory) Model {
	return &privateModel{inner: inner, mem: mem}
}

func (p *privateModel) Understand(ctx context.Context, ask string, turns []profilestore.Turn, _ profilestore.Memory, genres []string, c settings.Chattiness) (Understanding, error) {
	asks := make([]profilestore.Turn, 0, len(turns))
	for _, t := range turns {
		asks = append(asks, profilestore.Turn{Ask: t.Ask})
	}
	return p.inner.Understand(ctx, ask, asks, profilestore.Memory{}, genres, c)
}

func (p *privateModel) Pick(ctx context.Context, ask string, f Filters, candidates []Candidate, c settings.Chattiness) (PickResult, error) {
	f.AvoidGenres = without(f.AvoidGenres, p.mem.AvoidGenres)
	f.Genres = without(f.Genres, p.mem.Likes)

	labelled := make([]Candidate, 0, len(candidates))
	byLabel := map[string]string{}
	for _, x := range candidates {
		if x.Source == SourceForYou || x.Source == SourceWatchTonight {
			continue
		}
		label := fmt.Sprintf("c%d", len(labelled)+1)
		byLabel[label] = x.ItemID
		item := x.Item
		item.ItemID, item.TMDBID, item.PosterURL, item.RequestState = label, 0, "", ""
		item.Genres = slices.Clone(item.Genres)
		labelled = append(labelled, Candidate{Item: item, Source: x.Source, Like: x.Like})
	}
	if len(labelled) == 0 {
		// Nothing may go to the cloud; CheckPicks tops the answer up.
		return PickResult{}, nil
	}

	res, err := p.inner.Pick(ctx, ask, f, labelled, c)
	if err != nil {
		return res, err
	}
	picks := make([]Pick, 0, len(res.Picks))
	for _, pk := range res.Picks {
		if id, ok := byLabel[strings.TrimSpace(pk.ItemID)]; ok {
			picks = append(picks, Pick{ItemID: id, Reason: pk.Reason})
		}
	}
	res.Picks = picks
	return res, nil
}

// without returns names minus every name in drop, case ignored.
func without(names, drop []string) []string {
	var out []string
	for _, n := range names {
		if !containsFold(drop, n) {
			out = append(out, n)
		}
	}
	return out
}
