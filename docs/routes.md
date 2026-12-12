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
| 503 | `provider_unavailable` | Reserved for asks that need the model; unused so far. |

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

- `status` is `thinking`, `needs_steps`, `done` or `failed`. `thinking` is unused until the model writes answers.
- `round` and `steps` appear only while the status is `needs_steps`. An ask has at most 3 rounds; an exact-title ask uses one.
- `conversation_id` is new when the ask gave none, and the given one otherwise. Cue does not store conversations yet.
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

Cue asks only for `search_catalog` so far; later changes add the other kinds.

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
