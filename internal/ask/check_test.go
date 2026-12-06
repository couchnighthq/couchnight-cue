package ask

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

func cand(id string, runtime int, src Source, genres ...string) Candidate {
	return Candidate{Item: Item{ItemID: id, MediaType: "movie", Title: "Title " + id, RuntimeMinutes: runtime, Genres: genres}, Source: src}
}

func cardIDs(cards []Card) string {
	var ids []string
	for _, c := range cards {
		ids = append(ids, c.ItemID)
	}
	return strings.Join(ids, ",")
}

func TestHardFilterPairsGenres(t *testing.T) {
	c := []Candidate{
		cand("film", 100, SourceSearch, "Science Fiction"),
		cand("series", 45, SourceSearch, "Sci-Fi & Fantasy"),
		cand("lower", 90, SourceSearch, "science fiction"),
		cand("comedy", 90, SourceSearch, "Comedy"),
	}
	got := HardFilter(c, Filters{AvoidGenres: []string{"SCIENCE FICTION"}})
	if len(got) != 1 || got[0].ItemID != "comedy" {
		t.Fatalf("HardFilter = %+v, want only comedy", got)
	}
}

func TestCheckDropsPicksOutsideResults(t *testing.T) {
	c := []Candidate{cand("1", 90, SourceSearch), cand("2", 90, SourceSearch), cand("3", 90, SourceSearch), cand("4", 90, SourceSearch)}
	picks := []Pick{{"9", "not here"}, {"2", "two"}, {"2", "two again"}, {"3", "three"}, {"4", "four"}}
	cards := CheckPicks(picks, c, Filters{}, settings.ChattinessNormal)
	if cardIDs(cards) != "2,3,4" || cards[0].Reason != "two" {
		t.Fatalf("cards = %s %+v, want 2,3,4 with the model's reasons", cardIDs(cards), cards)
	}
}

func TestCheckEnforcesHardFilters(t *testing.T) {
	c := []Candidate{
		cand("long", 150, SourceSearch, "Comedy"),
		cand("unknown", 0, SourceSearch, "Comedy"),
		cand("horror", 90, SourceSearch, "Horror"),
		cand("ok1", 90, SourceSearch, "Comedy"),
		cand("ok2", 100, SourceSearch, "Comedy"),
		cand("ok3", 110, SourceSearch, "Comedy"),
	}
	f := Filters{RuntimeMax: 120, AvoidGenres: []string{"Horror"}}
	cards := CheckPicks([]Pick{{"long", "x"}, {"unknown", "x"}, {"horror", "x"}, {"ok1", "x"}, {"ok2", "x"}, {"ok3", "x"}}, c, f, settings.ChattinessNormal)
	if cardIDs(cards) != "ok1,ok2,ok3" {
		t.Fatalf("cards = %s, want ok1,ok2,ok3", cardIDs(cards))
	}
}

func TestCheckTopsUpToThreeAndCapsAtSix(t *testing.T) {
	c := []Candidate{
		cand("s1", 90, SourceSimilar), cand("q1", 90, SourceSearch), cand("w1", 90, SourceWatchTonight),
		cand("f1", 90, SourceForYou), cand("f2", 90, SourceForYou), cand("f3", 90, SourceForYou), cand("f4", 90, SourceForYou),
	}
	c[0].Like = "Arcane"
	cards := CheckPicks([]Pick{{"f1", "picked"}}, c, Filters{}, settings.ChattinessNormal)
	if cardIDs(cards) != "f1,s1,q1" {
		t.Fatalf("cards = %s, want f1 topped up with s1,q1", cardIDs(cards))
	}
	if cards[1].Reason != "Similar to Arcane." || cards[2].Reason != ReasonWords {
		t.Fatalf("top-up reasons = %q, %q", cards[1].Reason, cards[2].Reason)
	}
	var all []Pick
	for _, x := range c {
		all = append(all, Pick{ItemID: x.ItemID, Reason: "r"})
	}
	if cards := CheckPicks(all, c, Filters{}, settings.ChattinessNormal); len(cards) != MaxCards {
		t.Fatalf("got %d cards for 7 picks, want %d", len(cards), MaxCards)
	}
	if cards := FallbackCards(c, Filters{}, settings.ChattinessNormal); cardIDs(cards) != "s1,q1,w1,f1,f2,f3" || cards[2].Reason != ReasonWatchTonight || cards[3].Reason != ReasonForYou {
		t.Fatalf("fallback cards = %+v", cards)
	}
}

func TestBriefChattinessCuts(t *testing.T) {
	long := strings.Repeat("A very funny film about friends. ", 10)
	c := []Candidate{cand("1", 90, SourceSearch)}
	cards := CheckPicks([]Pick{{"1", long}}, c, Filters{}, settings.ChattinessBrief)
	if n := utf8.RuneCountInString(cards[0].Reason); n > 80 {
		t.Fatalf("brief reason has %d characters, want at most 80: %q", n, cards[0].Reason)
	}
	if got := CutReply("Here you go. These are funny! Enjoy?", settings.ChattinessBrief); got != "Here you go." {
		t.Fatalf("brief reply = %q, want one sentence", got)
	}
	if got := CutReply("One. Two. Three.", settings.ChattinessNormal); got != "One. Two." {
		t.Fatalf("normal reply = %q, want two sentences", got)
	}
	if n := utf8.RuneCountInString(CutReason(long, settings.ChattinessChatty)); n > 280 {
		t.Fatalf("chatty reason has %d characters", n)
	}
}

func TestCleanSuggestionsAndGenres(t *testing.T) {
	got := CleanSuggestions([]string{"Shorter", "", "Shorter", strings.Repeat("x", 41), "Newer", "Funnier", "Older"})
	if strings.Join(got, ",") != "Shorter,Newer,Funnier" {
		t.Fatalf("suggestions = %v", got)
	}
	list := GenreList([]string{"Horreur", "horror"})
	kept, dropped := KeepGenres([]string{"horreur", "HORROR", "Adam Sandler"}, list)
	if strings.Join(kept, ",") != "Horreur,Horror" || !dropped {
		t.Fatalf("KeepGenres = %v %v", kept, dropped)
	}
}

func TestAvoidsRule(t *testing.T) {
	remembered := []string{"Horror", "Science Fiction", "Western"}
	chat := []string{"Thriller", "horror"}
	said := []string{"War", "thriller"}
	wants := []string{"horror", "Sci-Fi & Fantasy"}
	avoid, overridden := Avoids(remembered, chat, said, wants)
	// Horror is wanted. Science Fiction would block its wanted TV pair
	// Sci-Fi & Fantasy. Repeats are dropped, case ignored.
	if strings.Join(avoid, ",") != "Western,Thriller,War" {
		t.Fatalf("avoid = %v, want Western, Thriller, War", avoid)
	}
	if strings.Join(overridden, ",") != "Horror,Science Fiction" {
		t.Fatalf("overridden = %v, want the remembered Horror and Science Fiction", overridden)
	}

	// TV pairs still apply to what is left: avoiding War drops a series
	// tagged only War & Politics.
	got := HardFilter([]Candidate{cand("series", 45, SourceSearch, "War & Politics"), cand("ok", 90, SourceSearch, "Comedy")}, Filters{AvoidGenres: avoid})
	if len(got) != 1 || got[0].ItemID != "ok" {
		t.Fatalf("HardFilter = %+v, want only ok", got)
	}

	// With no wants, nothing is overridden.
	if avoid, overridden := Avoids(remembered, nil, nil, nil); len(avoid) != 3 || len(overridden) != 0 {
		t.Fatalf("Avoids with no wants = %v, %v; want all three remembered and none overridden", avoid, overridden)
	}
}
