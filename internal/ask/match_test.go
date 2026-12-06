package ask

import (
	"reflect"
	"testing"
)

func TestSearchQueries(t *testing.T) {
	cases := []struct {
		text string
		want []string
	}{
		{"play The Incredibles", []string{"The Incredibles", "play The Incredibles"}},
		{"Watch Dune", []string{"Dune", "Watch Dune"}},
		{"put on Spider-Man", []string{"Spider-Man", "put on Spider-Man"}},
		{"PUT ON  Up", []string{"Up", "PUT ON  Up"}},
		{`"Dune"`, []string{"Dune", `"Dune"`}},
		{`play "Dune"`, []string{"Dune", `play "Dune"`}},
		{"“Dune”", []string{"Dune", "“Dune”"}},
		{"Play It Again, Sam", []string{"It Again, Sam", "Play It Again, Sam"}},
		{"  The Incredibles  ", []string{"The Incredibles"}},
		{"Watchmen", []string{"Watchmen"}},
		{"Playtime", []string{"Playtime"}},
		{"put onward", []string{"put onward"}},
		{"Play", []string{"Play"}},
		{"play  ", []string{"play"}},
	}
	for _, c := range cases {
		if got := SearchQueries(c.text); !reflect.DeepEqual(got, c.want) {
			t.Errorf("SearchQueries(%q) = %q, want %q", c.text, got, c.want)
		}
	}
}

func item(id, title string, year int) Item {
	return Item{ItemID: id, MediaType: "movie", Title: title, Year: year, RuntimeMinutes: 100, Rating: "PG", PosterURL: "/p/" + id}
}

func ok(stepID string, items ...Item) Result {
	return Result{StepID: stepID, OK: true, Items: items}
}

func TestTitleStartingWithPlayMatches(t *testing.T) {
	steps := SearchSteps(SearchQueries("Play It Again, Sam"))
	if len(steps) != 2 {
		t.Fatalf("steps = %v, want two searches", steps)
	}
	sam := item("42", "Play It Again, Sam", 1972)
	// The shorter search ("It Again, Sam") finds nothing; the full text finds the film.
	out := Decide(steps, []Result{ok(steps[0].StepID), ok(steps[1].StepID, sam)})
	if out.Status != StatusDone || len(out.Cards) != 1 || out.Cards[0].ItemID != "42" {
		t.Fatalf("Decide = %+v, want done with the card for item 42", out)
	}
}

func TestExactMatches(t *testing.T) {
	cases := []struct {
		query, title string
		want         bool
	}{
		{"the incredibles", "The Incredibles", true},
		{"THE INCREDIBLES", "The Incredibles", true},
		{"spiderman", "Spider-Man", true},
		{"Spider Man!", "Spider-Man", true},
		{"incredibles", "The Incredibles", false},
		{"the incredibles 2", "The Incredibles", false},
		{"amelie", "Amélie", false},
		{"Amélie", "amélie", true},
		{"...", "...", false},
	}
	for _, c := range cases {
		got := ExactMatches(c.query, []Item{item("1", c.title, 2004)})
		if (len(got) == 1) != c.want {
			t.Errorf("ExactMatches(%q, %q) = %v, want match %v", c.query, c.title, got, c.want)
		}
	}

	it := Item{ItemID: "9", TMDBID: 9806, MediaType: "movie", Title: "The Incredibles", Year: 2004, RuntimeMinutes: 115, Rating: "PG", PosterURL: "/img/9.jpg", Genres: []string{"Animation"}, Overview: "A family of heroes."}
	got := ExactMatches("the incredibles", []Item{it})
	want := Card{Kind: CardPlay, ItemID: "9", TMDBID: 9806, MediaType: "movie", Title: "The Incredibles", Year: 2004, RuntimeMinutes: 115, Rating: "PG", PosterURL: "/img/9.jpg", Reason: ReasonInLibrary}
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("card = %+v, want %+v", got, want)
	}
}

func TestExactMatchesSeveralAndMissingID(t *testing.T) {
	king94 := item("a", "The Lion King", 1994)
	king19 := item("b", "The Lion King", 2019)
	noID := item("", "The Lion King", 2011)
	other := item("c", "The Lion King II", 1998)

	got := ExactMatches("the lion king", []Item{king94, noID, other, king19})
	if len(got) != 2 || got[0].ItemID != "a" || got[1].ItemID != "b" {
		t.Fatalf("ExactMatches = %+v, want items a and b in Silo's order", got)
	}

	// The same items found by both searches appear once each.
	steps := SearchSteps(SearchQueries("play The Lion King"))
	out := Decide(steps, []Result{ok(steps[0].StepID, king94, king19), ok(steps[1].StepID, king19, king94)})
	if out.Status != StatusDone || len(out.Cards) != 2 || out.Cards[0].ItemID != "a" || out.Cards[1].ItemID != "b" {
		t.Fatalf("Decide = %+v, want two cards a and b", out)
	}

	// At most MaxCards cards.
	var many []Item
	for i := 0; i < 9; i++ {
		many = append(many, item(string(rune('a'+i)), "Hamlet", 1900+i))
	}
	if got := ExactMatches("hamlet", many); len(got) != MaxCards {
		t.Fatalf("ExactMatches gave %d cards, want %d", len(got), MaxCards)
	}
	steps = SearchSteps(SearchQueries("watch Hamlet"))
	out = Decide(steps, []Result{ok(steps[0].StepID, many...), ok(steps[1].StepID, many...)})
	if len(out.Cards) != MaxCards || out.Cards[0].ItemID != "a" {
		t.Fatalf("Decide gave %d cards starting %q, want %d starting a", len(out.Cards), out.Cards[0].ItemID, MaxCards)
	}
}

func TestNoMatchReply(t *testing.T) {
	steps := SearchSteps(SearchQueries("Dune"))
	out := Decide(steps, []Result{ok(steps[0].StepID, item("1", "Dune Drifter", 2020))})
	if out.Status != StatusDone || len(out.Cards) != 0 {
		t.Fatalf("Decide = %+v, want done with no cards", out)
	}
	if want := `I couldn't find "Dune" in your library.`; out.Reply != want {
		t.Fatalf("reply = %q, want %q", out.Reply, want)
	}

	// With a verb, the reply names the title, not the whole text.
	steps = SearchSteps(SearchQueries("play Dune"))
	out = Decide(steps, []Result{ok(steps[0].StepID), ok(steps[1].StepID)})
	if want := `I couldn't find "Dune" in your library.`; out.Reply != want {
		t.Fatalf("reply = %q, want %q", out.Reply, want)
	}
}

// A title with a quote mark or a backslash reaches the person as typed, not
// escaped.
func TestReplyKeepsTitleAsTyped(t *testing.T) {
	const title = `Dune "Part Two" \ Extended`
	steps := SearchSteps(SearchQueries(title))
	out := Decide(steps, []Result{ok(steps[0].StepID)})
	if want := `I couldn't find "Dune "Part Two" \ Extended" in your library.`; out.Reply != want {
		t.Fatalf("no-match reply = %q, want %q", out.Reply, want)
	}
	one := Decide(steps, []Result{ok(steps[0].StepID, item("1", title, 2024))})
	if want := `Here's "Dune "Part Two" \ Extended" from your library.`; one.Reply != want {
		t.Fatalf("one-card reply = %q, want %q", one.Reply, want)
	}
	two := Decide(steps, []Result{ok(steps[0].StepID, item("1", title, 2024), item("2", title, 2025))})
	if want := `I found 2 titles called "Dune "Part Two" \ Extended" in your library.`; two.Reply != want {
		t.Fatalf("two-card reply = %q, want %q", two.Reply, want)
	}
}
