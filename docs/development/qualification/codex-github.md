# Qualify Codex and GitHub together

This test drives a live Codex model through dac-plane's connector gateway to a
real GitHub App. Use a dedicated test issue. The run posts one comment and
checks that revoking the grant blocks the second write.

## Prepare the fixture

1. Export `DAC_CODEX_API_KEY_FILE` with the path to the model provider's credential file.
   From the repository root, start the [connector qualification stack](../../../deploy/compose/README.md#connector-profile).

   ```sh
   just stack-certs
   docker compose -p dac-codex-github --env-file .work/stack/compose.env \
     -f deploy/compose/compose.yaml -f deploy/compose/compose.dev.yaml \
     -f deploy/compose/compose.codex.yaml -f deploy/compose/compose.connector.yaml \
     --profile dev --profile qualification up -d --build \
     --scale sim-adapter=0 --scale connector-adapter=0
   ```

2. Connect the [real GitHub adapter](../../../adapters/github/README.md) using
   the connector provider ID and `connector-adapter` identity from the Compose
   binding. Keep the adapter running for the gateway and the cleanup step.
3. As the stack's `surface-owner`, register the fixture connection and complete
   browser consent over the [Surface API](../../guides/use/surface-api.md#connections-and-grants).
   Confirm that dac-plane reports the connection as active.
4. Authenticate `gh` with read access to the fixture issue so the test can
   check GitHub's comments independently of the adapter.

## Run the test

Export the fixture settings. The recipe reads `.work/stack/compose.env` from
the qualification stack.

| Variable | Value |
|---|---|
| `DAC_GITHUB_QUALIFICATION_CONNECTION` | Active fixture connection ID |
| `DAC_GITHUB_QUALIFICATION_OWNER`, `DAC_GITHUB_QUALIFICATION_REPO` | Test repository owner and name |
| `DAC_GITHUB_QUALIFICATION_ISSUE` | Test issue number |
| `DAC_GITHUB_QUALIFICATION_WRITE` | `true` to allow the test comment |

```sh
just qualify-codex-github-connector
```

The test inspects the proposed text, verifies there is no matching comment
before approval, then verifies that the approved operation succeeds and GitHub
shows exactly one matching comment. It revokes the grant while the next call
awaits approval, checks that the approval is cancelled and the second operation
is never dispatched, then checks that GitHub still shows the original comment.

## Clean up and record results

The runner revokes the test grant and stops the task. Remove the fixture
connection through the Surface API and confirm it reaches `removed` before
stopping the adapter or stack.

The tested revision and log are under `.work/github-connector-qualification/`.
Record the result on the [connector ticket](https://github.com/dac-plane/dac-plane/issues/137).

[Back to provider qualification](README.md)
