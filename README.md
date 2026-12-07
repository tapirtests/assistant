# Tapir Assistant

Tapir Assistant is a local HTTP service for generating and reviewing tests for a
Tapir v1 project. Ask for one scenario or a suite for an operation. The service
can propose additions, identify existing coverage, or ask for missing details.
It validates proposed changes with Tapir Core before returning a diff. Applied
scenarios run through the regular Tapir CLI.

## Build and choose a model provider

Use Go 1.25 or later on Unix. The service uses Unix file locks and listens on a
numeric loopback address. Start one instance per project directory. The
directory must contain `tapir.json` and be writable to apply proposals. It can
also contain `tapir.rules.json`.

```sh
go build -o ./tapir-assistant ./cmd/tapir-assistant

export TAPIR_LLM_PROVIDER=openai-compatible
export TAPIR_LLM_BASE_URL='http://127.0.0.1:8000/v1'
export TAPIR_LLM_MODEL='your-local-model'
./tapir-assistant -project /path/to/project -listen 127.0.0.1:8090
```

The default provider is `openai-compatible`. Set `TAPIR_LLM_BASE_URL` to an
OpenAI-compatible API base URL, such as a server hosting Qwen. Tapir appends
`/chat/completions`. The server must support `response_format: json_object`.
HTTP works for loopback providers, and remote providers require HTTPS. If the
server needs a credential, load `TAPIR_LLM_API_KEY` from your local secret store.

For GigaChat, save the **authorization key** from the provider account to a
private file. Use the same binary with:

```sh
export TAPIR_LLM_PROVIDER=gigachat
export TAPIR_LLM_MODEL=GigaChat-2
export TAPIR_LLM_GIGACHAT_KEY_FILE="$HOME/.config/tapir/gigachat-key"
export TAPIR_LLM_GIGACHAT_CA_FILE="$HOME/.config/tapir/russian-trusted-root-ca.pem"
./tapir-assistant -project /path/to/project -listen 127.0.0.1:8090
```

Point `TAPIR_LLM_GIGACHAT_CA_FILE` at the official PEM certificate from the
[GigaChat certificate instructions](https://developers.sber.ru/docs/ru/gigachat/certificates).
Omit the variable if your system already trusts that certificate. Tapir adds
the supplied certificate to the TLS trust store of the GigaChat client.
`TAPIR_LLM_GIGACHAT_SCOPE` defaults to `GIGACHAT_API_PERS`. Set it to
`GIGACHAT_API_B2B` or `GIGACHAT_API_CORP` if your project's access requires it.
Tapir exchanges the authorization key for a short-lived access token and
refreshes it automatically. Set `TAPIR_LLM_MODEL` to select a model your GigaChat
account can access. The default is `GigaChat-2`.

Declare project credentials as secret environment
variables in `tapir.json` and reference them with `{{env.NAME}}`. The model
receives project and chat context with sensitive values masked and environment
references preserved. Supply the project's runtime environment variables to the
service for trial runs.

## Use the API in a browser

Open [Swagger UI](http://127.0.0.1:8090/docs/) after starting the assistant.
Choose **Try it out** and **Execute** to send requests to this instance. Start
with `GET /v1/project`, copy the revision into `POST /v1/chat`, then use the
returned proposal ID to inspect, run, or apply the candidate. Swagger UI and
its assets ship with the binary.

## Review a proposal from the terminal

This shell example uses `curl` and `jq` with the rooms fixture. The suite can
return a mixture of additions, reuse, and clarification. The
[example projects](examples/README.md) include instructions for starting the rooms
API and setting `TAPIR_DEMO_BASE_URL` before starting the assistant.

```sh
api='http://127.0.0.1:8090'
revision=$(curl -fsS "$api/v1/project" | jq -er '.revision')

jq -n --arg revision "$revision" --arg message 'Напиши тесты для ручки GET /rooms/' \
  '{baseRevision: $revision, message: $message, group: "/root/rooms"}' |
  curl -fsS -H 'Content-Type: application/json' --data-binary @- "$api/v1/chat" > chat.json

jq '{cases, conversationId, proposalId, generation}' chat.json
jq -r '.diff // empty' chat.json
```

If the assistant asks a question, send the answer as a new `message` with
the same `baseRevision` and the returned `conversationId`. Set `requestId`
when you already know the operation ID. Omit `group` to target the root group.

If the response includes `proposalId`, inspect its two snapshots and run both
versions against a test API before applying the diff.

```sh
proposal=$(jq -er '.proposalId' chat.json)
proposal_url="$api/v1/proposals/$proposal"
curl -fsS "$proposal_url" | jq .

for version in base candidate; do
  jq -n --arg version "$version" '{version: $version}' |
    curl -fsS -H 'Content-Type: application/json' --data-binary @- \
      "$proposal_url/run" > "preview-$version.json"
done
jq '{status, target, summary}' preview-base.json preview-candidate.json
```

The version selects the captured project and rules, and the default trial
runs the selected group. Supply `scenarioId` to run a scenario call in
isolation, with optional `inputs` as its runtime values. Supply `requestId`
and any declared `inputs` to execute one request in isolation and inspect its
response. Inspect the JSON report's `status` for assertion failures. Trials
execute real HTTP requests, so a trial can change state on the target API.
Preview reads and trials leave the project's two files untouched. Start
stateful comparisons from equivalent API state.

After reviewing the diff, apply it explicitly.

```sh
curl -fsS -X POST "$proposal_url/apply" | jq .
tapir run --report run.json /path/to/project/tapir.json
```

Apply checks the revision of both files and saves them together. A stale
proposal returns HTTP 409. Fetch the current revision and regenerate after a
manual edit. To discard an unaccepted proposal, send `DELETE` to
`"$proposal_url"`. Saved scenarios can be run with the project environment
even when the assistant is stopped.

## Rules and limits

- A [rules file](examples/rooms/tapir.rules.json) stores confirmed behavior by
  stable ID, source, and applicable request IDs. Ask in chat to show, add,
  or revise a rule. Rule changes are proposals that require apply.
- Each generated assertion records its source in the rules file. It can cite
  a documented contract or a confirmed rule, or be labelled as a hypothesis.
  Operations come from the current project's request definitions. For a missing
  operation selected by ID or method and path, the assistant can read a local
  Swagger 2.0 JSON file from the project’s `spec.source`. It asks for
  clarification if it cannot represent the operation or resolve it uniquely.
- The service keeps up to 32 conversations and proposals together in memory,
  with a one-hour lifetime. Chat messages are limited to 8,192 bytes. Two
  chats or trials may run concurrently, and invalid model output gets up to
  three validation attempts per chat. The provider adapter also retries transient
  failures and honors `Retry-After` on HTTP 429. Each chat response includes
  the configured model, prompt version, validation attempt count, and token
  usage when the provider supplies it.

See the [OpenAPI contract](internal/api/openapi.json), also served as
`GET /openapi.json`, and the [acceptance commands](examples/README.md).
