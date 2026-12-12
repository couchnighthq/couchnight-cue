package ask

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// Filters is what an open ask asks for. The model proposes them; Cue's
// rules decide which are enforced. Only the runtime limits and AvoidGenres
// are hard rules: an item that breaks them never becomes a card. The rest
// only guide the model's picks.
type Filters struct {
	Query          string   `json:"query"`           // the round 2 search_catalog text
	ReferenceTitle string   `json:"reference_title"` // "like Arcane" leads to a similar step
	RuntimeMin     int      `json:"runtime_min"`     // minutes; 0 means none. Hard.
	RuntimeMax     int      `json:"runtime_max"`     // minutes; 0 means none. Hard.
	AvoidGenres    []string `json:"avoid_genres"`    // genre names only. Hard, merged with the profile's memory.
	Genres         []string `json:"genres"`          // genre names; a hint for the picks
	Mood           string   `json:"mood"`            // hint
	YearFrom       int      `json:"year_from"`       // hint
	YearTo         int      `json:"year_to"`         // hint
	Audience       string   `json:"audience"`        // hint; Silo applies only the asking profile's limits
}

// Source is the step a candidate came from. It picks the fixed reason a
// card gets when the model gave none.
type Source string

// Candidate sources, in the order Cue merges them.
const (
	SourceSimilar      Source = "similar"
	SourceSearch       Source = "search"
	SourceWatchTonight Source = "watch_tonight"
	SourceForYou       Source = "for_you"
)

// Candidate is a title the app found that Cue may show.
type Candidate struct {
	Item
	Source Source
	// Like is the reference title for a similar candidate ("Arcane").
	Like string
}

// Fixed reasons for cards the model did not word.
const (
	ReasonWords        = "Matches the words you typed."
	ReasonWatchTonight = "On your Watch Tonight list."
	ReasonForYou       = "Recommended for you."
)

// SourceReason is the fixed reason for a card from c's source.
func SourceReason(c Candidate) string {
	switch c.Source {
	case SourceSimilar:
		return "Similar to " + c.Like + "."
	case SourceWatchTonight:
		return ReasonWatchTonight
	case SourceForYou:
		return ReasonForYou
	default:
		return ReasonWords
	}
}

// Pick is one title the model chose, with its one line on why.
type Pick struct{ ItemID, Reason string }

// PickResult is the model's answer to the pick call.
type PickResult struct {
	Picks       []Pick
	Reply       string
	Suggestions []string // follow-up chips
}

// Limits on what the model writes.
const (
	// MinCards is how many cards Cue tops a checked answer up to.
	MinCards = 3
	// MaxCandidates is how many candidates the model sees.
	MaxCandidates = 50
	// MaxSuggestions and MaxSuggestionRunes bound the follow-up chips.
	MaxSuggestions     = 3
	MaxSuggestionRunes = 40
)

// SiloGenres are the genre names Silo stores, from TMDB: the movie names
// Silo validates (silo-server internal/api/handlers/watch_tonight_cards.go)
// and TMDB's TV names. Libraries tagged locally or in another language carry
// other names; Cue learns those from results (profilestore Entry.SeenGenres).
var SiloGenres = []string{
	"Action", "Adventure", "Animation", "Comedy", "Crime", "Documentary", "Drama",
	"Family", "Fantasy", "History", "Horror", "Music", "Mystery", "Romance",
	"Science Fiction", "Thriller", "War", "Western",
	"Action & Adventure", "Kids", "News", "Reality", "Sci-Fi & Fantasy", "Soap",
	"Talk", "War & Politics",
}

// tvPairs maps a movie genre (lowercase) to the TMDB TV genres that hold it,
// so avoiding "Science Fiction" also hides a series tagged only
// "Sci-Fi & Fantasy".
var tvPairs = map[string][]string{
	"action":          {"action & adventure"},
	"adventure":       {"action & adventure"},
	"science fiction": {"sci-fi & fantasy"},
	"fantasy":         {"sci-fi & fantasy"},
	"war":             {"war & politics"},
}

// avoidSet is every genre name (lowercase) an item must not carry under f,
// with the TV pairs added.
func avoidSet(names []string) map[string]bool {
	set := map[string]bool{}
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		if n == "" {
			continue
		}
		set[n] = true
		for _, tv := range tvPairs[n] {
			set[tv] = true
		}
	}
	return set
}

// passes reports whether it meets f's hard rules: the runtime limits (an
// unknown runtime fails a set limit) and the genres to avoid.
func passes(it Item, f Filters, avoid map[string]bool) bool {
	if (f.RuntimeMax > 0 || f.RuntimeMin > 0) && it.RuntimeMinutes <= 0 {
		return false
	}
	if f.RuntimeMax > 0 && it.RuntimeMinutes > f.RuntimeMax {
		return false
	}
	if f.RuntimeMin > 0 && it.RuntimeMinutes < f.RuntimeMin {
		return false
	}
	for _, g := range it.Genres {
		if avoid[strings.ToLower(strings.TrimSpace(g))] {
			return false
		}
	}
	return true
}

// HardFilter keeps the candidates that meet f's runtime limits and avoid
// none of f.AvoidGenres, compared case-insensitively and with each movie
// genre's TV pair. Order is kept.
func HardFilter(c []Candidate, f Filters) []Candidate {
	avoid := avoidSet(f.AvoidGenres)
	var out []Candidate
	for _, x := range c {
		if passes(x.Item, f, avoid) {
			out = append(out, x)
		}
	}
	return out
}

// CheckPicks turns the model's picks into cards. A pick becomes a card only
// when it names a candidate, has not been picked already, and meets f's hard
// rules. A pick without a reason gets its source's fixed reason. Fewer than
// MinCards kept picks are topped up from the candidates in order with their
// fixed reasons; more than MaxCards are cut. Reasons are cut to ch's length.
func CheckPicks(p []Pick, c []Candidate, f Filters, ch settings.Chattiness) []Card {
	avoid := avoidSet(f.AvoidGenres)
	byID := map[string]Candidate{}
	for _, x := range c {
		if x.ItemID != "" {
			if _, dup := byID[x.ItemID]; !dup {
				byID[x.ItemID] = x
			}
		}
	}
	cards := []Card{}
	used := map[string]bool{}
	add := func(x Candidate, reason string) {
		if strings.TrimSpace(reason) == "" {
			reason = SourceReason(x)
		}
		card := playCard(x.Item)
		card.Reason = CutReason(reason, ch)
		cards = append(cards, card)
		used[x.ItemID] = true
	}
	for _, pk := range p {
		if len(cards) == MaxCards {
			break
		}
		x, ok := byID[pk.ItemID]
		if !ok || used[pk.ItemID] || !passes(x.Item, f, avoid) {
			continue
		}
		add(x, pk.Reason)
	}
	for _, x := range c {
		if len(cards) >= MinCards {
			break
		}
		if x.ItemID == "" || used[x.ItemID] || !passes(x.Item, f, avoid) {
			continue
		}
		add(x, "")
	}
	return cards
}

// FallbackCards are up to MaxCards candidates that meet f, in order, each
// with its source's fixed reason.
func FallbackCards(c []Candidate, f Filters, ch settings.Chattiness) []Card {
	picks := make([]Pick, 0, len(c))
	for _, x := range c {
		picks = append(picks, Pick{ItemID: x.ItemID})
	}
	return CheckPicks(picks, c, f, ch)
}

// reasonRunes and replySentences are the chattiness limits.
var (
	reasonRunes = map[settings.Chattiness]int{
		settings.ChattinessBrief: 80, settings.ChattinessNormal: 160, settings.ChattinessChatty: 280,
	}
	replySentences = map[settings.Chattiness]int{
		settings.ChattinessBrief: 1, settings.ChattinessNormal: 2, settings.ChattinessChatty: 4,
	}
)

func limitFor(m map[settings.Chattiness]int, ch settings.Chattiness) int {
	if n, ok := m[ch]; ok {
		return n
	}
	return m[settings.ChattinessNormal]
}

// CutReason cuts a card's reason to ch's length: 80, 160 or 280 characters,
// at a word break where one is near, ending in "…" when cut.
func CutReason(s string, ch settings.Chattiness) string {
	s = strings.Join(strings.Fields(s), " ")
	max := limitFor(reasonRunes, ch)
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)[:max-1]
	if i := lastSpace(r); i > max/2 {
		r = r[:i]
	}
	return strings.TrimRightFunc(string(r), func(c rune) bool { return unicode.IsSpace(c) || unicode.IsPunct(c) }) + "…"
}

func lastSpace(r []rune) int {
	for i := len(r) - 1; i >= 0; i-- {
		if unicode.IsSpace(r[i]) {
			return i
		}
	}
	return -1
}

// CutReply keeps the first 1, 2 or 4 sentences of the model's reply, for
// brief, normal or chatty.
func CutReply(s string, ch settings.Chattiness) string {
	s = strings.Join(strings.Fields(s), " ")
	max := limitFor(replySentences, ch)
	count := 0
	for i, c := range s {
		if c != '.' && c != '!' && c != '?' {
			continue
		}
		next := i + 1
		if next < len(s) && s[next] != ' ' {
			continue
		}
		count++
		if count == max {
			return s[:next]
		}
	}
	return s
}

// CleanSuggestions keeps up to MaxSuggestions non-empty, distinct chips of
// at most MaxSuggestionRunes characters.
func CleanSuggestions(in []string) []string {
	out := []string{}
	for _, s := range in {
		s = strings.Join(strings.Fields(s), " ")
		if s == "" || utf8.RuneCountInString(s) > MaxSuggestionRunes || slices.Contains(out, s) {
			continue
		}
		if len(out) == MaxSuggestions {
			break
		}
		out = append(out, s)
	}
	return out
}

// GenreList is SiloGenres plus extra names not already in it, case ignored.
// It is the list the model may choose genres from.
func GenreList(extra ...[]string) []string {
	out := slices.Clone(SiloGenres)
	for _, names := range extra {
		for _, n := range names {
			n = strings.TrimSpace(n)
			if n != "" && !containsFold(out, n) {
				out = append(out, n)
			}
		}
	}
	return out
}

func containsFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, s) })
}

// KeepGenres returns the names in list (case ignored), spelled as list
// spells them, and reports whether it dropped any.
func KeepGenres(names, list []string) ([]string, bool) {
	var out []string
	dropped := false
	for _, n := range names {
		i := slices.IndexFunc(list, func(x string) bool { return strings.EqualFold(x, strings.TrimSpace(n)) })
		if i < 0 {
			dropped = true
			continue
		}
		if !slices.Contains(out, list[i]) {
			out = append(out, list[i])
		}
	}
	return out, dropped
}
