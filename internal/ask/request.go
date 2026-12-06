package ask

import "fmt"

// Request cards offer titles the library does not have, for the person to
// ask the server owner to add. Silo decides who may request and whether a
// request needs the owner's approval; Cue only asks the app what Silo says.
//
// After a round-1 word search finds no exact title, round 2 also asks the
// app for two request steps: request_status (may this profile request?) and
// search_request_media (Silo's search of titles to request, from TMDB, the
// movie and TV database Silo uses). Round 2 is the one round every path has
// free: an open ask may use round 3 for similar titles. A follow-up gets no
// request steps, since "shorter" narrows an earlier answer and is no title.

// Request step kinds.
const (
	// KindRequestStatus asks the app to call Silo's getRequestStatus. The
	// result carries may_request.
	KindRequestStatus = "request_status"
	// KindSearchRequestMedia asks the app to call Silo's searchRequestMedia
	// with params.query.
	KindSearchRequestMedia = "search_request_media"
)

// Step ids of the request steps. They appear at most once in an ask.
const (
	stepRequestStatus = "request-status"
	stepRequestSearch = "request-search"
)

// CardRequest is a title the library lacks that the profile may request.
const CardRequest = "request"

// MaxRequestCards is the most Request cards one answer holds.
const MaxRequestCards = 3

// Fixed reasons on Request cards.
const (
	ReasonRequest   = "Not in your library yet. You can request it."
	ReasonRequested = "Not in your library yet. It has already been requested."
)

// Request states on a card: the title already has an active Silo request.
const (
	RequestWaiting   = "waiting_for_approval"
	RequestRequested = "requested"
)

// notRequestableQuota is Silo's not_requestable_reason when the account has
// used up its requests.
const notRequestableQuota = "quota_exceeded"

// Fixed reply sentences about Request cards.
const (
	replyQuotaUsed    = "You've used up your requests for now."
	replyRequestLoose = "Nothing in your library fits, but you can request one of these."
)

func replyRequestExact(title string, requested bool) string {
	if requested {
		return fmt.Sprintf(`"%s" isn't in your library yet, and it has already been requested.`, title)
	}
	return fmt.Sprintf(`"%s" isn't in your library yet, but you can request it.`, title)
}

// RequestSteps are the two request steps for the cleaned ask (the title the
// person typed, without quotes or a leading "play").
func RequestSteps(cleanedAsk string) []Step {
	return []Step{
		{StepID: stepRequestStatus, Kind: KindRequestStatus, Params: map[string]any{}},
		{StepID: stepRequestSearch, Kind: KindSearchRequestMedia, Params: map[string]any{"query": cleanedAsk}},
	}
}

// isRequestStep reports whether id is one of the request steps.
func isRequestStep(id string) bool {
	return id == stepRequestStatus || id == stepRequestSearch
}

// RequestCards turns the request steps' results into Request cards and the
// sentence the reply starts with.
//
// It returns no card unless status came back ok with may_request true and
// search came back ok. A failed or unsupported request_status step therefore
// means "may not request". Items with an item_id (the library has them) or
// without a tmdb_id are skipped, and so is an item Silo marks not
// requestable (used-up quota, blocked, requests off), unless it already has
// an active request. Titles that exactly match the ask, by letters and
// digits, come first; other titles appear only when the library gave no
// card (libraryCards == 0). At most MaxRequestCards are returned, in Silo's
// order. Cue applies no runtime limit: Silo's request search has no runtime.
//
// avoid is the ask's hard list of genres to avoid, the same list the library
// cards meet. A title that exactly matches the ask keeps its card whatever
// its genres, because the person named it. Any other title is skipped when it
// carries an avoided genre (each movie genre's TV pair included, as for
// library cards), or when avoid is set and the title has no genres: Silo's
// request search sends none, so Cue cannot tell that the title is safe.
//
// prefix is "" when there are no cards, except that a title dropped for a
// used-up quota gives "You've used up your requests for now."
func RequestCards(cleanedAsk string, status, search Result, libraryCards int, avoid []string) (cards []Card, prefix string) {
	if !status.OK || status.MayRequest == nil || !*status.MayRequest || !search.OK {
		return nil, ""
	}
	key := matchKey(cleanedAsk)
	avoidNames := avoidSet(avoid)
	var exact, loose []Card
	quota := false
	seen := map[string]bool{}
	for _, it := range search.Items {
		if it.ItemID != "" || it.TMDBID <= 0 {
			continue
		}
		id := fmt.Sprintf("%s/%d", it.MediaType, it.TMDBID)
		if seen[id] {
			continue
		}
		isExact := key != "" && matchKey(it.Title) == key
		if !isExact && len(avoidNames) > 0 && (len(it.Genres) == 0 || !passes(it, Filters{}, avoidNames)) {
			continue
		}
		state := requestStateFromSilo(it.RequestState)
		if it.Requestable != nil && !*it.Requestable && state == "" {
			if it.NotRequestableReason == notRequestableQuota && (isExact || libraryCards == 0) {
				quota = true
			}
			continue
		}
		seen[id] = true
		if isExact {
			exact = append(exact, requestCard(it, state))
		} else {
			loose = append(loose, requestCard(it, state))
		}
	}
	cards = exact
	if libraryCards == 0 {
		cards = append(cards, loose...)
	}
	if len(cards) > MaxRequestCards {
		cards = cards[:MaxRequestCards]
	}
	switch {
	case len(exact) > 0:
		return cards, replyRequestExact(exact[0].Title, exact[0].RequestState != "")
	case len(cards) > 0:
		return cards, replyRequestLoose
	case quota:
		return nil, replyQuotaUsed
	}
	return nil, ""
}

func requestCard(it Item, state string) Card {
	reason := ReasonRequest
	if state != "" {
		reason = ReasonRequested
	}
	return Card{
		Kind:           CardRequest,
		TMDBID:         it.TMDBID,
		MediaType:      it.MediaType,
		Title:          it.Title,
		Year:           it.Year,
		RuntimeMinutes: it.RuntimeMinutes,
		Rating:         it.Rating,
		PosterURL:      it.PosterURL,
		Reason:         reason,
		RequestState:   state,
	}
}

// requestStateFromSilo maps the state of a title's active Silo request to
// the card's request_state. Silo sends only pending, approved or processing
// in a search result; "" means no active request.
//
//	pending              -> "waiting_for_approval"
//	approved, processing -> "requested"
func requestStateFromSilo(state string) string {
	switch state {
	case "pending":
		return RequestWaiting
	case "approved", "processing":
		return RequestRequested
	}
	return ""
}

// withRequests puts the Request cards before the library cards and their
// sentence before reply. The library cards are cut so the answer holds at
// most MaxCards. When only Request cards remain, their sentence is the
// whole reply, since it already says the library has nothing. avoid is the
// hard list of genres to avoid that RequestCards applies.
func withRequests(o openState, cleanedAsk, reply string, cards []Card, avoid []string) (string, []Card) {
	if !o.askedRequests {
		return reply, cards
	}
	req, prefix := RequestCards(cleanedAsk, o.requestStatus, o.requestSearch, len(cards), avoid)
	if len(cards)+len(req) > MaxCards {
		cards = cards[:MaxCards-len(req)]
	}
	switch {
	case prefix == "":
		return reply, cards
	case len(cards) == 0 && len(req) > 0:
		return prefix, req
	default:
		return prefix + " " + reply, append(req, cards...)
	}
}
