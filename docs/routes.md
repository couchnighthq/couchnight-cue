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

The ask routes and the page use Silo access `authenticated`: any signed-in account. The model list is an `admin` route (see "Admin routes" below). Each has Silo's 10 second limit and no streaming. Bodies are JSON unless noted.

| Route | Who | Request | Answer |
|---|---|---|---|
| `GET /` | any signed-in profile | none | 200, the "What Cue can do" page as HTML |
| `GET /v1/status` | any signed-in account, profile or not | none | 200 `{"provider_ready": bool}` |
| `POST /v1/asks` | a profile | `{text, conversation_id?}` | 202 `{"ask_id": "…"}` |
| `GET /v1/asks/{ask_id}` | the profile that asked | none | 200, the ask (below) |
| `POST /v1/asks/{ask_id}/results` | the profile that asked | `{round, results[]}` | 202 `{}`; the app goes back to polling |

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

Cue asks for `search_catalog`, `for_you`, `watch_tonight` and `similar` so far; a later change adds the request kinds.

- A result is `{step_id, ok, items[]?, may_request?, error?}`. The app sends `ok: false` with `error: "unsupported_step"` for a kind it does not know, or `error: "silo_error"` when Silo failed.
- An item is `{item_id?, tmdb_id?, media_type, title, year, runtime_minutes, rating, genres[], overview, poster_url, request_state?}`.
- A card is `{kind: "play" | "request", item_id?, tmdb_id?, media_type, title, year, runtime_minutes, rating, poster_url, reason, request_state?}`.
- Cue ignores a result whose `step_id` it did not ask for. When no step it asked for comes back `ok: true`, the ask ends `failed` with "I couldn't search your library just now. Try again."

### How Cue answers an exact title

1. Cue trims the text and surrounding quote marks. A leading "play", "watch" or "put on" is dropped only as a whole word followed by more text, so "Watchmen" stays as typed.
2. When dropping leaves a shorter title, round 1 has two `search_catalog` steps: the shorter title first, then the full text, so "Play It Again, Sam" still matches. Otherwise it has one.
3. Text that names no title, such as "play", ends the ask `done` at once with "Which title should I play?" and no steps.
4. A title matches when its letters and digits equal the searched text, case ignored: "spiderman" matches Spider-Man, "incredibles" does not match The Incredibles, and "amelie" does not match Amélie.
5. Every match with an `item_id` becomes a Play card with the reason "Found in your library.", in Silo's order, without repeats, at most 6.
6. With no match, the reply is `I couldn't find "<title>" in your library.`

### How Cue answers an open ask

An ask whose word search finds no exact title goes to the model. Cue's rules decide what the model may do: the model only proposes filters, picks from the results and words the reasons.

1. The results route answers 202 at once and the ask shows `thinking`. In the background the model reads the ask, with the profile's remembered genres, into filters: search words, a named title ("like Arcane"), runtime limits, genres to avoid, and hints (genres, mood, years, who is watching).
2. Round 2 asks for `search_catalog` with the model's search words (when it gave any), `for_you`, `watch_tonight`, and `search_catalog` for the named title.
3. When round 2 finds the named title by its exact name, round 3 asks for `similar` with its `item_id`. An open ask therefore takes 2 or 3 rounds.
4. Cue merges the candidates in the order similar, search, watch tonight, for you; drops items without `item_id`, repeats and the named title itself; applies the hard filters; and keeps 50. The hard filters are the runtime limits (a title with no runtime fails a set limit, which drops most series) and the genres to avoid, matched case-insensitively. Avoiding a movie genre also avoids TMDB's TV genre that holds it: "Science Fiction" also drops "Sci-Fi & Fantasy".
5. In the background the model picks titles. A pick becomes a card only when it names a candidate, is not a repeat and meets the hard filters. Fewer than 3 cards are topped up from the candidates in order; at most 6 are shown. The reply carries up to 3 `suggestions` for follow-up chips.
6. Chattiness cuts each reason to 80, 160 or 280 characters and the reply to 1, 2 or 4 sentences (brief, normal, chatty).

Both model calls ask for a structured answer: a JSON object that follows a schema (Ollama's `format`), with reasoning off (Ollama's `"think": false`), and the understand prompt holds today's date. An answer Cue cannot read gets one more try. Each model call, its retry included, has a 30 second limit. When the model is unreachable, too slow or answers something Cue cannot read, Cue answers without chips:

- When reading the ask failed, the cards are up to 6 word-search results whose title holds a word of the ask, as a whole word and ignoring stop words such as "the", "movies" or "recent", minus the profile's remembered genres to avoid, each with "Matches the words you typed." When no title holds one, the ask ends with no cards and "I didn't catch that. Try naming a title, a mood or a genre."
- When only picking failed, the cards are the first 6 checked candidates, each with the reason for its source: "Matches the words you typed.", "Similar to <title>.", "On your Watch Tonight list." or "Recommended for you."
- When no candidate passes the filters, the ask ends with no cards and "Nothing in your library fits that right now."
- When every candidate step fails, the ask ends `failed` with the retry reply.

A follow-up (`conversation_id` of a conversation the profile holds) skips the word search: the ask starts `thinking`, and the model sees the conversation's recent turns. When the model fails, Cue asks one `search_catalog` round for the text and answers from it as above.

### Profile memory

Cue keeps one entry per account and profile in Silo's instance state, under `profile/<account id>/<profile id>`: lasting genre preferences, the genre names seen in that profile's results, and recent conversations (README, "Where Cue keeps its data"). Cue reads it only for the account and profile in Silo's headers.

- Only lasting preferences ("I never want horror", "I love heists") are remembered, as genres to avoid and liked genres. A one-off ("not animated") narrows only that ask. The model forgets a preference when told the opposite.
- The model may name genres only from Silo's genre names plus the names Cue has seen in this profile's results, so a library tagged "Horreur" can be matched. A preference that is not a genre ("no Adam Sandler") is not saved, and the reply says Cue can only remember genres.
- Cue saves the turn before the ask ends. When saving fails, the ask still ends with its answer, and that turn is not saved.

### Admin routes

Silo answers 401 to a caller who is not signed in and 403 to a signed-in non-admin before an `admin` route reaches Cue. Cue also answers 403 `{"error":"admin_only"}` when `X-Silo-User-Role` is not `admin`.

| Method and path | Access | What it does |
|---|---|---|
| `GET /v1/admin/models` | admin | Lists the saved provider's chat models within 8 seconds as `{"success", "message", "options": [{"value", "label"}]}`, sorted, with the model id as both `value` and `label`. This is the live-options shape CouchNight web's plugin settings form reads for the Model dropdown (couchnighthq/couchnight-web#10). A provider that lists none gives `success: true`, `options: []` and "The provider lists no chat models. Type the model name instead." A failure gives `success: false` and Cue's own message, never the provider's text. |

Every route request, whatever its path, also starts a background load of the saved model when the provider has not loaded it (see `internal/warm` and the README's "Loading the model").

## Ask jobs

Cue keeps ask jobs only in memory, keyed by account and profile together. A job expires 10 minutes after it starts, and each profile keeps at most 20; a 21st ask drops that profile's oldest. A plugin restart loses every job, and the app then gets `ask_expired`.

## Cue never calls Silo

Cue answers asks only from the results the app posts. The app runs every Silo lookup with its own session, so Silo applies the profile's limits and request rules.

- Cue makes no request to Silo's API and holds no Silo credentials: no account API key (`Bearer sa_…`), no `X-Profile-Id` and no `X-Profile-Token`.
- The ask code (`internal/ask`, `internal/routes`) imports no HTTP client and no Silo host client. Silo's host catalog calls (`ListLibraryMedia`, `CheckMediaPresence`, `GetCatalogStats`) take no profile, so they would show a profile titles its limits hide. `internal/ask/imports_test.go` fails when either package imports one.
- Every route test runs with the outbound-request recorder (`internal/testkit/outbound`), which fails the test on a request to its fake Silo server or one carrying a Silo credential.
- Cue takes the account only from `X-Silo-User-Id` and the profile only from `X-Silo-Profile-Id`, never from the request body or the model, and treats every result as data.

### Log

Cue writes one JSON line per event to stderr, with hclog's keys (`@level`, `@message`, `@timestamp`, `@module`), which Silo's plugin host copies into its own log:

- `model call failed` (error): the call's `kind` (`understand` or `pick`), `duration_ms` and `error`. An unreadable answer first logs `model answer unreadable, trying once more` (warn).
- `step failed` (warn): the `ask_id`, `round`, step `kind` and the app's `error_code` (`missing` when the step came back without a result, `other` when the error is not a code).
- `ask falls back` (warn): the `ask_id`, the `reason` (`understand_failed`, `pick_failed`, `no_model`) and the `answer` Cue gives instead.

A line never holds the ask text, titles, or account or profile ids.
