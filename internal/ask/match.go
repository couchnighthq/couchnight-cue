package ask

import (
	"fmt"
	"strings"
	"unicode"
)

// Limits from the route contract.
const (
	// MaxTextRunes is the longest ask text, in characters.
	MaxTextRunes = 500
	// MaxCards is the most cards one answer holds.
	MaxCards = 6
	// MaxRounds is the most rounds of steps one ask may take. Exact-title
	// asks use one.
	MaxRounds = 3
)

// ReasonInLibrary is the reason on every exact-match Play card.
const ReasonInLibrary = "Found in your library."

// Fixed one-sentence replies. Chattiness applies once the model writes replies.
const (
	replyWhichTitle   = "Which title should I play?"
	replySearchFailed = "I couldn't search your library just now. Try again."
)

func replyNoMatch(title string) string {
	return fmt.Sprintf(`I couldn't find "%s" in your library.`, title)
}

func replyFound(title string, n int) string {
	if n == 1 {
		return fmt.Sprintf(`Here's "%s" from your library.`, title)
	}
	return fmt.Sprintf(`I found %d titles called "%s" in your library.`, n, title)
}

// leadingVerbs are dropped from the start of an ask, only as whole words.
var leadingVerbs = []string{"put on", "play", "watch"}

// trimQuotes removes spaces and surrounding quote marks.
func trimQuotes(s string) string {
	return strings.TrimSpace(strings.Trim(strings.TrimSpace(s), `"'“”‘’`))
}

// dropVerb returns s without a leading "play", "watch" or "put on", matched
// as whole words and case ignored, and reports whether it dropped one. The
// verb alone ("play") gives "" and true.
func dropVerb(s string) (string, bool) {
	lower := strings.ToLower(s)
	for _, v := range leadingVerbs {
		if lower == v {
			return "", true
		}
		if strings.HasPrefix(lower, v) && len(lower) > len(v) && unicode.IsSpace(rune(lower[len(v)])) {
			return strings.TrimSpace(s[len(v):]), true
		}
	}
	return s, false
}

// cleanTitle is the title an ask names: the text without surrounding quotes
// and without a leading verb. It is "" for text such as "play".
func cleanTitle(text string) string {
	rest, _ := dropVerb(trimQuotes(text))
	return trimQuotes(rest)
}

// SearchQueries returns the searches round 1 asks for. The full text (spaces
// trimmed) is always searched. When dropping surrounding quotes or a leading
// whole-word "play", "watch" or "put on" leaves a shorter title, that title
// comes first, so "Play It Again, Sam" still matches through the full text.
func SearchQueries(text string) []string {
	full := strings.TrimSpace(text)
	if short := cleanTitle(full); short != "" && short != full {
		return []string{short, full}
	}
	return []string{full}
}

// SearchSteps makes one search_catalog step per query, with ids unique
// within the ask.
func SearchSteps(queries []string) []Step {
	steps := make([]Step, 0, len(queries))
	for i, q := range queries {
		steps = append(steps, Step{
			StepID: fmt.Sprintf("search-%d", i+1),
			Kind:   KindSearchCatalog,
			Params: map[string]any{"query": q},
		})
	}
	return steps
}

// matchKey keeps only letters and digits, lowercased. Accents stay, so
// "amelie" does not match "Amélie".
func matchKey(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// ExactMatches keeps items whose title equals q by letters and digits, case
// ignored, in the order Silo returned them, as Play cards. Items without
// item_id are dropped, since the app could not play them, and so is a
// repeated item_id. It returns at most MaxCards cards.
func ExactMatches(q string, items []Item) []Card {
	key := matchKey(q)
	if key == "" {
		return nil
	}
	var cards []Card
	seen := map[string]bool{}
	for _, it := range items {
		if len(cards) == MaxCards {
			break
		}
		if it.ItemID == "" || seen[it.ItemID] || matchKey(it.Title) != key {
			continue
		}
		seen[it.ItemID] = true
		cards = append(cards, playCard(it))
	}
	return cards
}

func playCard(it Item) Card {
	return Card{
		Kind:           CardPlay,
		ItemID:         it.ItemID,
		TMDBID:         it.TMDBID,
		MediaType:      it.MediaType,
		Title:          it.Title,
		Year:           it.Year,
		RuntimeMinutes: it.RuntimeMinutes,
		Rating:         it.Rating,
		PosterURL:      it.PosterURL,
		Reason:         ReasonInLibrary,
	}
}

// Outcome is Cue's answer once a round's results are in.
type Outcome struct {
	Status Status
	Reply  string
	Cards  []Card
}

// Decide answers an ask from the results the app posted for steps. Results
// for steps Cue did not ask for are ignored. When no asked step came back ok
// (each failed or is missing), the ask fails with the retry reply. Otherwise
// every exact match becomes a Play card, the shorter search's first, with
// no repeats and at most MaxCards.
func Decide(steps []Step, results []Result) Outcome {
	byStep := map[string]Result{}
	for _, r := range results {
		if _, dup := byStep[r.StepID]; !dup {
			byStep[r.StepID] = r
		}
	}

	anyOK := false
	cards := []Card{}
	seen := map[string]bool{}
	for _, st := range steps {
		r, found := byStep[st.StepID]
		if !found || !r.OK {
			continue
		}
		anyOK = true
		for _, c := range ExactMatches(stepQuery(st), r.Items) {
			if len(cards) < MaxCards && !seen[c.ItemID] {
				seen[c.ItemID] = true
				cards = append(cards, c)
			}
		}
	}
	if !anyOK {
		return Outcome{Status: StatusFailed, Reply: replySearchFailed, Cards: []Card{}}
	}

	title := ""
	if len(steps) > 0 {
		title = stepQuery(steps[0])
	}
	if len(cards) == 0 {
		return Outcome{Status: StatusDone, Reply: replyNoMatch(title), Cards: cards}
	}
	return Outcome{Status: StatusDone, Reply: replyFound(title, len(cards)), Cards: cards}
}

func stepQuery(st Step) string {
	q, _ := st.Params["query"].(string)
	return q
}
