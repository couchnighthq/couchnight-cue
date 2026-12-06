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

Silo's plugin settings form shows two panels, each with its own Save and Test connection button.

**Provider** (Silo settings entry `settings`):

| Key | What it is | Default |
|---|---|---|
| `provider` | the kind of server that runs the model; `ollama` only, the same type name Silo's own AI settings use | `ollama` |
| `address` | the provider's base URL | `http://192.168.1.224:11434` |
| `api_key` | a secret field; Cue sends it as a Bearer header, only to `address`, and only when it is set | empty |
| `cloud_private` | with a cloud provider, ask it not to keep or train on Cue's requests | on |
| `chattiness` | how much Cue says: brief, normal or chatty; brief is one short line per card and a one-sentence reply | normal |

**Model** (Silo settings entry `model`, optional): the model id, such as `gemma4:26b`. With no saved entry Cue uses `gemma4:26b`. The model has its own entry so that Cue's model page can save it without writing the API key back.

A bad saved value never stops Cue from starting. An unknown chattiness or a value of the wrong type falls back to that field's default. A blank or malformed address, or a provider other than `ollama`, is kept and fails Test connection with a message that names it.

### Test connection

Test connection checks the values on the form, saved or not, in this order, and stops at the first failure:

1. **Address**: the provider answers at the address.
2. **API key**: the provider accepts the key, or "not needed" when none is set.
3. **Model**: the model is in the provider's model list. A name without a tag, such as `gemma4`, matches `gemma4:latest`.
4. **Tool call**: the model answers a test request by calling a tool. A model that cannot call tools is refused.

Cue allows the check 17 seconds, under Silo's 20. A model that takes longer to load gets "model is loading, try again". When everything passes, Silo shows its own "Connection successful."; otherwise it shows one line from Cue, for example: "Address: passed. API key: not needed. Model: model gemma4:26x not found. Tool call: not run." Messages never contain the key or the address.

## The model page

An admin can pick Cue's model from a list instead of typing it. In Silo's admin menu choose **Cue model**. The page lists the chat models the provider reports, with the saved model selected; Cue leaves out embedding, speech and image models by the same name rule Silo uses. A saved model the provider does not list stays selected and is marked "not on the provider". When the provider lists no models, or does not answer within 8 seconds, the page shows a text field holding the saved model instead.

**Save** stores the model in the Silo settings entry `model` and nothing else, so it never touches the API key or the address. Cue switches to the new model at once, then runs the four Test connection checks and shows each one. Silo stops any plugin route after 10 seconds, so Cue stops the checks at 8; a model the provider has not loaded yet often shows "model is loading, try again". Press **Check again** after a short wait.

After you save the Provider panel on Silo's settings form, the running Cue can keep the old address and key for up to a minute, until Silo restarts it. In that minute the page lists models and runs checks against the old provider. Nothing saved is lost; press Check again after a minute.

Do not put `model` in a Silo deployment document. Silo then keeps the document's value and still reports the page's save as a success, so Cue runs the picked model only until its next restart.

The page's sign-in lasts five minutes and renews each time the page calls Cue. After a longer idle spell, Save says the sign-in ran out; open the page again from the admin menu.

## Where Cue keeps its data

- **Settings** live in Silo's plugin settings (the form above), with `api_key` stored as a secret.
- **Lasting data** lives in Silo's instance state, a per-plugin store that Silo encrypts and includes in its backups, limited to 256 keys of 256 KB each. One key per profile, `profile/<account id>/<profile id>`, holds that profile's memory and its last few conversations; the oldest conversations are dropped when the entry nears 256 KB. Profile ids repeat across accounts, so the key names both. The later incident log takes a few more keys. Nothing is stored there yet.
- **Ask jobs** live only in Cue's memory and expire after minutes. Silo stops an idle plugin after 30 minutes, which also clears them.
- Cue writes no data file to disk.

## Package layout

Later changes add to this layout and do not rename it.

| Package | Holds |
|---|---|
| `main` (repository root) | `manifest.json`, wiring |
| `internal/settings` | `Settings`, `Parse`, `Holder` (the running settings) |
| `internal/provider` | the adapter interface (`Adapter`), its request and answer types, errors, `New` |
| `internal/provider/ollama` | the Ollama adapter; each later provider is a sibling package that registers itself with `provider.Register` |
| `internal/provider/adapters` | loads every adapter; every package that calls `provider.New` imports it |
| `internal/provider/fakeollama` | a fake Ollama server for tests |
| `internal/check` | the configuration check: `Run`, `Result`, `Report`, `Server` |
| `internal/routes` | `Router`, which later changes register their web routes on |
| `internal/admin` | the model page and its two admin routes |

Web routes are listed in [docs/routes.md](docs/routes.md).
