# Cue's web routes

Silo forwards requests under `/api/v2/plugin-content/plugins/{installation_id}/` to Cue, which answers them through `internal/routes.Router`. A request that matches no route gets 404 with the body `{"error":"not_found"}`.

## How a path matches

`Router.Register` takes an exact path, such as `/v1/admin/models`, or a path ending in `/*`, such as `/v1/asks/*`. A `/*` path matches the prefix itself (`/v1/asks`) and anything below it (`/v1/asks/abc`), but not `/v1/askszzz`. An exact path wins over a prefix, and a longer prefix wins over a shorter one, the same rule Silo uses to pick the plugin route. The handler gets the full request path.

## Who is asking

Silo sets these headers from its own session and drops any `X-Silo-` header the caller sent, so Cue can trust them:

| Header | Meaning |
|---|---|
| `X-Silo-User-Id` | the account |
| `X-Silo-User-Role` | `admin` for an account with Silo's admin role |
| `X-Silo-Profile-Id` | the household profile Silo verified for the request; empty when none was picked |

Profile ids repeat across accounts, so Cue keys anything per profile by account and profile together: `profile/<account id>/<profile id>`. A profile's primary flag (`X-Silo-Profile-Primary`) marks the household parent and is not the admin role.

## Routes

All routes use Silo access `authenticated`: any signed-in account. Each has Silo's 10 second limit and no streaming. Bodies are JSON unless noted.

| Route | Who | Request | Answer |
|---|---|---|---|
| `GET /` | any signed-in profile | none | 200, the "What Cue can do" page as HTML |
| `GET /v1/status` | any signed-in account, profile or not | none | 200 `{"provider_ready": bool}` |
| `POST /v1/asks` | a profile | `{text, conversation_id?}` | 202 `{"ask_id": "…"}` |
| `GET /v1/asks/{ask_id}` | the profile that asked | none | 200, the ask (below) |
| `POST /v1/asks/{ask_id}/results` | the profile that asked | `{round, results[]}` | 202 `{}`; the app goes back to polling |
| `POST /v1/request-outcomes` | a profile | `{conversation_id, media_type, tmdb_id, silo_status, silo_state?, silo_problem_type?}` | 200 `{outcome, reason?, reply}` (below) |

`GET /` is the manifest's one navigable user route, labelled "Cue". Silo lists a plugin to signed-in profiles only when it has a user setting or such a route, so this page is what makes Silo list Cue in `listPluginSettings` and makes the web show a "Cue" sidebar link.

`provider_ready` is true when the settings name a provider, an address and a model. Cue fills defaults for all three, so it is true on a fresh install; exact-title asks need no model. The route calls no model.

`GET /v1/asks/*` and `POST /v1/asks/*` are registered as prefixes. Cue splits the ask id and `/results` from the path itself and answers any other path below `/v1/asks`, such as `GET /v1/asks` or `/v1/asks/<id>/extra`, with the router's 404 `{"error":"not_found"}`.

### Errors

A Contract error is a JSON body `{"error":"<code>"}`:

| Status | Code | When |
|---|---|---|
| 403 | `no_profile` | Silo verified no profile for the request (no `X-Silo-Profile-Id`). Cue answers this before reading the body. |
| 404 | `ask_expired` | The ask id is unknown, more than 10 minutes old, dropped, or belongs to another account or profile. |
| 409 | `wrong_round` | The results are not for the ask's open round, including results posted twice or for an ask that already ended. |
| 503 | `provider_unavailable` | Reserved; unused so far. When the model is down, Cue still answers (see below). |

A malformed body, empty text or text over 500 characters gets 400 with `{"message":"…"}` and no error code. The apps show their general error text for any answer without a Contract code.

### An ask

```json
{
  "status": "needs_steps",
  "round": 1,
  "steps": [{"step_id": "search-1", "kind": "search_catalog", "params": {"query": "The Incredibles"}}],
  "conversation_id": "…",
  "reply": "",
  "cards": [],
  "suggestions": []
}
```

- `status` is `thinking`, `needs_steps`, `done` or `failed`. `thinking` means the model is working in the background; the app keeps polling.
- `round` and `steps` appear only while the status is `needs_steps`. An ask has at most 3 rounds; an exact-title ask uses one.
- `conversation_id` is the given one when the asking account and profile hold that conversation, and a new one otherwise, including when the id belongs to another profile or account.
- A `failed` ask carries its message in `reply`, not as an error code.
- `cards` and `suggestions` are always lists, possibly empty.

### Steps and results

A step is `{step_id, kind, params}`. The app runs it with its own signed-in Silo session and posts one result per step.

| Kind | Silo call the app makes | Result |
|---|---|---|
| `search_catalog` | `queryCatalogItems` with `params.query` | `items[]` |
| `for_you` | `getForYouMain` / `listForYouRows` | `items[]` |
| `watch_tonight` | `getWatchTonight` | `items[]` |
| `similar` | `listSimilar` for `params.item_id` | `items[]` |
| `request_status` | `getRequestStatus` | `{may_request}` |
| `search_request_media` | `searchRequestMedia` with `params.query` | `items[]` with `tmdb_id`, `media_type` and any active request's `state` |

Cue sends `request_status` with empty `params`, and `search_request_media` with the title the ask names in `params.query`.

- A result is `{step_id, ok, items[]?, may_request?, error?}`. The app sends `ok: false` with `error: "unsupported_step"` for a kind it does not know, or `error: "silo_error"` when Silo failed.
- An item is `{item_id?, tmdb_id?, media_type, title, year, runtime_minutes, rating, genres[], overview, poster_url, request_state?, requestable?, not_requestable_reason?}`. In a `search_request_media` item, `request_state` is Silo's state of an active request (`pending`, `approved` or `processing`), and `requestable` and `not_requestable_reason` are Silo's, as the search result gives them.
- A card is `{kind: "play" | "request", item_id?, tmdb_id?, media_type, title, year, runtime_minutes, rating, poster_url, reason, request_state?}`.
- Cue ignores a result whose `step_id` it did not ask for. When no library step it asked for comes back `ok: true`, the ask ends `failed` with "I couldn't search your library just now. Try again." The request steps do not count here.

### How Cue answers an exact title

1. Cue trims the text and surrounding quote marks. A leading "play", "watch" or "put on" is dropped only as a whole word followed by more text, so "Watchmen" stays as typed.
2. When dropping leaves a shorter title, round 1 has two `search_catalog` steps: the shorter title first, then the full text, so "Play It Again, Sam" still matches. Otherwise it has one.
3. Text that names no title, such as "play", ends the ask `done` at once with "Which title should I play?" and no steps.
4. A title matches when its letters and digits equal the searched text, case ignored: "spiderman" matches Spider-Man, "incredibles" does not match The Incredibles, and "amelie" does not match Amélie.
5. Every match with an `item_id` becomes a Play card with the reason "Found in your library.", in Silo's order, without repeats, at most 6.
6. With no match, the reply is `I couldn't find "<title>" in your library.`

### How Cue answers an open ask

An ask whose word search finds no exact title goes to the model. Cue's rules decide what the model may do: the model only proposes filters, picks from the results and words the reasons.

1. The results route answers 202 at once and the ask shows `thinking`. In the background the model reads the ask, with the profile's remembered genres, into filters: search words, a named title ("like Arcane"), runtime limits, genres the person said to leave out, and hints (genres, mood, years, who is watching). Degrees such as "not too scary" go in the mood and remove no title. A wish such as "something a little scary" names a wanted genre, Horror.
2. Round 2 asks for `search_catalog` with the model's search words (when it gave any), `for_you`, `watch_tonight`, and `search_catalog` for the named title.
3. When round 2 finds the named title by its exact name, round 3 asks for `similar` with its `item_id`. An open ask therefore takes 2 or 3 rounds.
4. Cue merges the candidates in the order similar, search, watch tonight, for you; drops items without `item_id`, repeats and the named title itself; applies the hard filters; and keeps 50. The hard filters are the runtime limits (a title with no runtime fails a set limit, which drops most series) and the genres to avoid, matched case-insensitively. Avoiding a movie genre also avoids TMDB's TV genre that holds it: "Science Fiction" also drops "Sci-Fi & Fantasy". The genres to avoid are the profile's remembered ones, the conversation's (below) and the ones this ask said, minus any genre this ask wants.
5. In the background the model picks titles. A pick becomes a card only when it names a candidate, is not a repeat and meets the hard filters. Fewer than 3 cards are topped up from the candidates in order; at most 6 are shown. The reply carries up to 3 `suggestions` for follow-up chips.
6. Chattiness cuts each reason to 80, 160 or 280 characters and the reply to 1, 2 or 4 sentences (brief, normal, chatty).

Each model call has its own 30 second limit. When the model is unreachable, too slow or answers something Cue cannot read, Cue answers without chips:

- When reading the ask failed, the cards are up to 6 word-search results, minus the profile's remembered genres to avoid and the conversation's, each with "Matches the words you typed."
- When only picking failed, the cards are the first 6 checked candidates, each with the reason for its source: "Matches the words you typed.", "Similar to <title>.", "On your Watch Tonight list." or "Recommended for you."
- When no candidate passes the filters, the ask ends with no cards and "Nothing in your library fits that right now."
- When every candidate step fails, the ask ends `failed` with the retry reply.

### Request cards

A Request card (`kind: "request"`) offers a title the library lacks. Silo decides whether the profile may request and whether a request needs the owner's approval; Cue holds no request settings.

1. When round 1 finds no exact library title, round 2 also holds `request_status` and `search_request_media` for the title the ask names (the text without quotes or a leading "play"). Round 2 is the one round every path has free. When the model cannot read the ask, round 2 holds only these two steps, and the word-search answer follows.
2. A follow-up gets no request steps: "shorter" narrows an earlier answer and is no title.
3. Cue makes no Request card unless `request_status` came back `ok` with `may_request: true`. A failed or unsupported step means "may not request".
4. Cue skips items with an `item_id` (the library has them), items without a `tmdb_id`, and items with `requestable: false` unless they have an active request. When the account has used up its requests (`not_requestable_reason: quota_exceeded`), the reply starts "You've used up your requests for now."
5. A title that exactly matches the ask, by the rule for exact titles above, gets a Request card before the library cards. Other titles get Request cards only when no library card is left. At most 3 Request cards are shown, in Silo's order, and the whole answer holds at most 6 cards.
6. Cue applies no runtime limit to Request cards: Silo's request search gives no runtime. Request cards meet the same genres to avoid as the library cards, and when the model could not read the ask, the profile's remembered ones plus the conversation's. A title the ask names exactly keeps its card whatever its genres. Any other title is dropped when it has an avoided genre, or when any genre is avoided and the title has no genres. Silo's request search sends no genres today, so under an avoid only exactly named titles get Request cards.
7. The reason is "Not in your library yet. You can request it." A title with an active request gets `request_state` instead of a Request button: `pending` gives `waiting_for_approval`, and `approved` or `processing` give `requested`. Its reason is "Not in your library yet. It has already been requested."
8. The reply starts with `"<title>" isn't in your library yet, but you can request it.` for an exact match, or is "Nothing in your library fits, but you can request one of these." when only Request cards remain.

### A request outcome

The app calls Silo's `createRequest` itself and posts Silo's answer to `POST /v1/request-outcomes`. `silo_problem_type` is the last segment of the `type` in Silo's error body. Cue calls neither Silo nor the model for this route.

| Silo answer | `outcome` | `reason` | `reply` |
|---|---|---|---|
| 2xx, `silo_state: pending` | `waiting_for_approval` | none | "Sent. It's waiting for approval." |
| any other 2xx | `requested` | none | "Sent. It's been requested." |
| 403 `permission_denied` | `not_allowed` | `requests_off` | "Requests are off for this profile." |
| 409 `capability_disabled` | `not_allowed` | `requests_off` | "Requests are off for this profile." |
| 409 `conflict` | `not_allowed` | `already_requested` | "That title has already been requested." |
| 429 `rate_limited` | `not_allowed` | `quota_exceeded` | "You've used up your requests for now." |
| anything else | `not_allowed` | `failed` | "The request didn't go through. Try again later." |

Silo also answers 409 `conflict` for a title already in the library. Cue never offers a Request card for one, so the conflict nearly always means someone requested the title in between. The reply names no title, because the body carries none.

Cue adds the reply as one turn to the conversation when the profile's entry holds `conversation_id`. A missing, expired or unknown id, or another profile's, still gets the answer, and Cue writes nothing.

### Follow-ups

A follow-up (`conversation_id` of a conversation the profile holds) skips the word search: the ask starts `thinking`, and the model sees the conversation's recent turns. When the model fails, Cue asks one `search_catalog` round for the text and answers from it as above.

### Genres to avoid in a conversation

- A genre the person says to leave out ("no horror") is saved on the conversation and left out of every later ask in it, even when the model's reading of a follow-up drops it. It is not remembered for other conversations.
- A genre the current ask wants wins over an avoid. Cue ignores a remembered avoid for that ask only, and removes the genre from the conversation's avoids and its pending avoids for the rest of the conversation.

### Asking before remembering

- A lasting statement ("I never want horror", "I love heists") becomes a pending preference on the conversation. A pending avoid leaves titles out of this conversation, and a pending like guides its picks. The reply ends "Want me to remember that you never want Horror?", and the chips "Remember that" and "Just this time" replace the model's `suggestions`.
- "Remember that" saves the pending preferences to the profile's memory: "Got it. I'll remember that you never want Horror." "Just this time" keeps them out of memory: "Okay, only for this chat." Cue does not offer them again in that conversation, and a pending avoid stays one of its avoids. An unanswered offer ends with the conversation.
- When an ask overrides a remembered avoid ("something a little scary" with Horror remembered), the reply adds "You asked me to always leave out Horror. Want me to forget that?" with the chip "Forget it". "Forget it" answers "Done. I'll stop leaving out Horror." and removes it from memory.
- Cue answers a chip's text (case, spaces and end punctuation ignored) at once, as a `done` ask with no cards, no steps and no model call. With nothing waiting for it, the reply is "There's nothing waiting for an answer." and Cue saves nothing. In a conversation the profile holds, the answer keeps its `conversation_id`; in any other, including another profile's or account's, it gets a new one. When saving fails, the reply is "I couldn't save that just now. Try again in a moment." with the same chips, and the offer still waits.
- A forget statement ("actually, horror is fine") removes the genre at once from memory, from the pending preferences and from the conversation's avoids.

### Profile memory

Cue keeps one entry per account and profile in Silo's instance state, under `profile/<account id>/<profile id>`: lasting genre preferences, the genre names seen in that profile's results, and recent conversations with their avoids and pending preferences (README, "Where Cue keeps its data"). Cue reads it only for the account and profile in Silo's headers.

- Only lasting preferences the person answered "Remember that" to are remembered, as genres to avoid and liked genres. A one-off ("not animated", "no horror") holds for that conversation only. The model forgets a preference when told the opposite.
- The model may name genres only from Silo's genre names plus the names Cue has seen in this profile's results, so a library tagged "Horreur" can be matched. A preference that is not a genre ("no Adam Sandler") is not saved, and the reply says Cue can only remember genres.
- Cue saves the turn before the ask ends. When saving fails, the ask still ends with its answer, and that turn is not saved.

## Ask jobs

Cue keeps ask jobs only in memory, keyed by account and profile together. A job expires 10 minutes after it starts, and each profile keeps at most 20; a 21st ask drops that profile's oldest. A plugin restart loses every job, and the app then gets `ask_expired`.

## Cue never calls Silo

Cue answers asks only from the results the app posts. The app runs every Silo lookup with its own session, so Silo applies the profile's limits and request rules.

- Cue makes no request to Silo's API and holds no Silo credentials: no account API key (`Bearer sa_…`), no `X-Profile-Id` and no `X-Profile-Token`.
- The ask code (`internal/ask`, `internal/routes`) imports no HTTP client and no Silo host client. Silo's host catalog calls (`ListLibraryMedia`, `CheckMediaPresence`, `GetCatalogStats`) take no profile, so they would show a profile titles its limits hide. `internal/ask/imports_test.go` fails when either package imports one.
- Every route test runs with the outbound-request recorder (`internal/testkit/outbound`), which fails the test on a request to its fake Silo server or one carrying a Silo credential.
- Cue takes the account only from `X-Silo-User-Id` and the profile only from `X-Silo-Profile-Id`, never from the request body or the model, and treats every result as data.
