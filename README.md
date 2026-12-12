# Cue

Cue is CouchNight's assistant. It runs inside Silo, CouchNight's media server, as a plugin. Cue asks a language model, run by a provider the owner chooses, to answer requests such as "something short and funny" from the household's own libraries. Ollama, a server that runs models locally, is the only provider so far.

Cue is a Go program that Silo starts as a separate process and talks to over gRPC. It is built with Silo's plugin library, `github.com/Silo-Server/silo-plugin-sdk`, pinned at v0.35.0 (the version our Silo's own source pins). The library only adds to its v1 contract, so a plugin built on v0.35.0 also runs on newer Silo releases.

## Build

You need Go 1.27.4 or later. Commands assume the repository root is the working directory.

```bash
make test      # go test ./...
make vet       # go vet ./...
make package   # builds dist/couchnight-cue
```

`make package` builds one static Linux x86-64 file, `dist/couchnight-cue`. Silo runs `dist/couchnight-cue manifest` when the file is uploaded; the binary prints its manifest with a checksum of itself.

## Upload to Silo

1. Sign in to Silo as an admin and open the admin Plugins page.
2. Upload `dist/couchnight-cue` as it is (no zip needed).
3. Open Cue in the plugin list and fill in its settings.

Silo's Test connection button needs a Silo built from commit f7d9edb06 or later, which added the plugin configuration check.

## Settings

Silo's plugin settings form shows one panel, **Provider and model** (Silo settings entry `settings`), with one Save and one Test connection button:

| Key | What it is | Default |
|---|---|---|
| `provider` | the kind of server that runs the model; `ollama` only, the same type name Silo's own AI settings use | `ollama` |
| `address` | the provider's base URL | `http://192.168.1.224:11434` |
| `api_key` | a secret field; Cue sends it as a Bearer header, only to `address`, and only when it is set | empty |
| `model` | the model id, such as `gemma4:26b` | `gemma4:26b` |
| `cloud_private` | with a cloud provider, ask it not to keep or train on Cue's requests | on |
| `chattiness` | how much Cue says: brief, normal or chatty; brief is one short line per card and a one-sentence reply | normal |

An earlier version of Cue kept the model in a settings entry of its own, `model`. Cue now ignores that entry, so pick the model again once after upgrading.

A bad saved value never stops Cue from starting. An unknown chattiness or a value of the wrong type falls back to that field's default. A blank or malformed address, or a provider other than `ollama`, is kept and fails Test connection with a message that names it.

### Test connection

Test connection checks the values on the form, saved or not, in this order, and stops at the first failure:

1. **Address**: the provider answers at the address.
2. **API key**: the provider accepts the key, or "not needed" when none is set.
3. **Model**: the model is in the provider's model list. A name without a tag, such as `gemma4`, matches `gemma4:latest`.
4. **Tool call**: the model answers a test request by calling a tool. A model that cannot call tools is refused.

Cue allows the check 17 seconds, under Silo's 20. A model that takes longer to load gets "model is loading, try again". When everything passes, Silo shows its own "Connection successful."; otherwise it shows one line from Cue, for example: "Address: passed. API key: not needed. Model: model gemma4:26x not found; the provider has gemma4:26b, qwen3:32b. Tool call: not run." A missing model's message names the provider's chat models, at most 20 and then "and N more". Messages never contain the key or the address.

### Picking the model

CouchNight's web app shows the Model field as a dropdown of the chat models the provider reports, with the saved model selected. It fills the dropdown from Cue's admin route `GET /v1/admin/models` (see [docs/routes.md](docs/routes.md)), which the manifest names in the settings schema with `"x-couchnight-options-route"`. Cue leaves out embedding, speech and image models by the same name rule Silo uses. When the provider lists no chat models, or Cue cannot reach it, the field stays a text box with one line saying why. Pick a model and press Save, as for every other setting.

Silo's own web app ignores that keyword and shows a text box. Type the model id; a misspelt one makes Test connection list the provider's models.

The list comes from the saved settings. After you save a new address or key, Silo restarts Cue and the dropdown lists the new provider's models.

### Loading the model

Ollama loads a model into memory on its first request, which can take longer than Test connection's 17 seconds. Silo runs Test connection in a temporary copy of Cue and stops it when the check returns, which makes Ollama abort a load that the check started. So the running Cue loads the saved model instead: on each request to one of Cue's web routes, it asks Ollama whether the saved model is loaded (`GET /api/ps`) and, when it is not and no load is running, starts one load in the background that no request can cancel. CouchNight web asks for the model list after a save, which starts the load; Test connection then says "model is loading, try again" until the load ends, and passes after that. A failed load, or a model Ollama unloaded after its keep-alive time (5 minutes by default), is loaded again on the next route request. If Ollama cannot be reached, Cue starts no load and asks again on the next request.

Silo's own web app calls no Cue route after a save, so there Test connection says "loading" until something calls one. A model picked but not yet saved is not loaded either.

## Where Cue keeps its data

- **Settings** live in Silo's plugin settings (the form above), with `api_key` stored as a secret.
- **Lasting data** lives in Silo's instance state, a per-plugin store that Silo encrypts and includes in its backups, limited to 256 keys of 256 KB each. One key per account and profile, `profile/<account id>/<profile id>`, holds that profile's genres to avoid and liked genres (at most 20 each), the genre names Cue has seen in its results (at most 100) and its conversations: the last 10 turns of each, dropped after 24 hours idle, and the oldest dropped once the entry passes 200 KB. Profile ids repeat across accounts, so the key names both. A write only succeeds at the version Cue read, so two Silo servers cannot overwrite each other's change; Cue retries a conflict up to 3 times and otherwise answers without saving the turn. An older Silo that keeps no versions cannot check this, so there the last write wins: memory still loads and saves, but two asks of one profile that end at the same moment can lose one turn. The later incident log takes a few more keys.
- **Ask jobs** live only in Cue's memory and expire after minutes. Silo stops an idle plugin after 30 minutes, which also clears them.
- Cue writes no data file to disk.

## Package layout

Later changes add to this layout and do not rename it.

| Package | Holds |
|---|---|
| `main` (repository root) | `manifest.json`, wiring |
| `internal/settings` | `Settings`, `Parse`, `Holder` (the running settings) |
| `internal/provider` | the adapter interface (`Adapter`), `Loader` for providers that load models into memory, its request and answer types, errors, `New`, `ChatModelIDs` |
| `internal/provider/ollama` | the Ollama adapter; each later provider is a sibling package that registers itself with `provider.Register` |
| `internal/provider/adapters` | loads every adapter; every package that calls `provider.New` imports it |
| `internal/provider/fakeollama` | a fake Ollama server for tests, with scripted tool calls and structured answers, scripted raw text, a request log and a down mode |
| `internal/check` | the configuration check: `Run`, `Result`, `Report`, `Server` |
| `internal/routes` | `Router`, which later changes register their web routes on; the status, ask and results routes (`RegisterAsk`) and the "What Cue can do" page (`RegisterPage`) |
| `internal/ask` | ask jobs (`Store`), exact-title matching, the open path that asks the model (`Asker`, `Model`), the rule checks on its picks, and the step, result and card types of the route contract |
| `internal/profilestore` | each profile's entry in instance state (`Store`, `Entry`), and an in-memory instance state for tests |
| `internal/modelclient` | `ask.Model` over the provider adapter: the understand and pick calls, as structured answers with reasoning off and one retry; it holds the HTTP client so the ask code does not |
| `internal/testkit/outbound` | the outbound-request recorder: route tests fail when Cue calls Silo or sends a Silo credential |
| `internal/admin` | the admin route that lists the provider's chat models |
| `internal/warm` | loads the saved model in the background on each route request |
| `internal/cuelog` | Cue's stderr log: hclog-style JSON lines, never the ask text, titles or profile ids |

Web routes are listed in [docs/routes.md](docs/routes.md).
