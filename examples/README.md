# Acceptance fixtures

The rooms project includes a handwritten availability check, a documented read
by ID and a confirmed rule for a filter with no matches. Room `101` exists and
`999999` is reserved for misses. The products project documents how to create a
product, update its price and read it back. Its rule requires the previous price
to survive a rejected update.

Both projects use `TAPIR_DEMO_BASE_URL` to select the API implementation. Start
the healthy fixture from the assistant module with:

```sh
go run ./examples/demoapi/cmd -addr 127.0.0.1:8080
```

Add `-defective` to return a room for missing filters and IDs and to save a
rejected negative price while still sending HTTP 422.

## Run the acceptance dialogs

Build these binaries from the assistant module. If working with adjacent
checkouts, the core CLI build uses the adjacent `core` module.

```sh
bin_dir=$(mktemp -d)
go build -o "$bin_dir/tapir-assistant" ./cmd/tapir-assistant
go build -o "$bin_dir/demo-api" ./examples/demoapi/cmd
(cd ../core && go build -o "$bin_dir/tapir" ./cmd/tapir)
```

Run the acceptance harness with Python 3.9 or later. It starts the binaries on
loopback ports and creates fresh copies of the fixture projects.

```sh
python3 examples/acceptance/run.py \
  --assistant "$bin_dir/tapir-assistant" \
  --tapir "$bin_dir/tapir" \
  --demo-api "$bin_dir/demo-api" \
  --output "$bin_dir/acceptance" \
  --fake
```

For a live model, [configure the provider](../README.md#build-and-choose-a-model-provider)
and omit `--fake`. Choose a fresh output directory for each invocation. To run
a subset, repeat `--flow` with `suite`, `missing-list`, `missing-id`, or
`products`. For one live request with an explicitly selected operation, use
`--flow selected-id`. The fixture provider intentionally sends an unknown input
on the first suite draft, then repairs it when the assistant returns validation
feedback.

Each flow saves the chat response, the diff, reports for the base and candidate
previews, individual request previews for rooms, and CLI reports for the same saved project on both API implementations.
The harness checks that previews leave both workspace files intact, a concurrent
rules edit leads to a conflict, and applying the same proposal twice preserves
the saved project. The fake-provider run also rejects a proposal before applying
it. Model settings and attempt counts from each chat response go into `model.json`.
Provider credentials are never written
to the report directory.

A successful acceptance run includes expected failures on the defective API.
The reports identify the exact assertions: a nonempty rooms array at HTTP 200,
HTTP 200 for a missing ID, or price `-1` after the API correctly returned HTTP
422 on the update.
