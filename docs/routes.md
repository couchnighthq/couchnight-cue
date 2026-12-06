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

Silo answers 401 to a caller who is not signed in and 403 to a signed-in non-admin before an `admin` route reaches Cue. Cue also answers 403 `{"error":"admin_only"}` when `X-Silo-User-Role` is not `admin`.

| Method and path | Access | What it does |
|---|---|---|
| `GET /v1/admin/models` | admin | Lists the saved provider's chat models within 8 seconds as `{"success", "message", "models": [{"id"}]}`, sorted, the shape Silo's own AI provider model list uses. A provider that lists none gives `success: true` and `models: []`. A failure gives `success: false` and Cue's own message, never the provider's text. |
| `PUT /v1/admin/model` | admin | Body `{"model": "qwen3:32b"}`; the model is trimmed and must be 1 to 200 characters. Cue writes exactly `{"model": ...}` to the Silo settings entry `model`, switches its running model, runs the four configuration checks within 8 seconds and answers `{"model", "checks": [{"name", "passed", "message"}]}`. Sending the same model again only reruns the checks. Errors: 400 `bad_body`, `model_required` or `model_too_long`; 502 `save_failed` when Silo did not store the entry. |
| `GET /admin/model/` | admin | The model page, listed in Silo's admin menu as "Cue model". `text/html; charset=utf-8`, `Cache-Control: no-store`. Its script sends `PUT` to the relative `../../v1/admin/model`. |
