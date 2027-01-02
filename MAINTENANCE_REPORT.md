## 2027-01-02: HTTPS polling follows no redirect on a client assigned after `Connect`

Why: every request of the HTTPS polling transport has the access key in its URL. `connectAttempt` (`transport.go`) stores a copy of the client that follows no redirect, but `HTTPTransport.HTTPClient` is an exported field, and `request` used whatever was in it: a client assigned after `Connect` followed redirects again.

Caveats first: a hub address that redirects HTTPS polling stops working on every client; that is the point. Not run: `go test -race`, `govulncheck`, the fuzzer, Windows and macOS, a real hub. The pull request's CI has not run: GitHub Actions is off in this repository.

Changed:

- `transport.go`: `request` sends through `withoutRedirects(t.HTTPClient)` (new), a copy made for each request whose `CheckRedirect` returns `http.ErrUseLastResponse`. The 3xx answer is then the existing `ErrConnection` "HTTP <path> status <code>". A nil `HTTPClient` means `http.DefaultClient` instead of a panic. `connectAttempt` and `control.go` are unchanged.
- Review finding, same day (CodeRabbit, pull request 126), checked and fixed: a `Location` that `net/http` cannot parse was quoted whole in the error, before any redirect policy is asked, key included when the answer repeated the request's query. The copy now sends through `noLocation`, which takes `Location` off a 3xx answer, so the error is the status. The tests got a fourth target, an address that cannot be parsed and repeats the query, and check `LastError` too.
- `http_redirect_test.go` (new): a redirect to another host, to the same host without TLS and to the same host, for 301, 302, 303, 307 and 308, on a client with no redirect policy and on one whose policy allows every redirect, for each of the transport's requests; and on a live session whose client is swapped after `Connect`, for a send and a poll. The transport in these tests opens no connection. Each checks that the hub's address is asked once and nothing else, that the error names neither the key nor the new address, and that the caller's client is left as it was.
- `contracts/sdk-parity.json`: new sha256 of `transport.go` wherever it is evidence, `http_redirect_test.go` added under `runtime` with a sentence in the reason, and the Python reference `8fffb9096b07` (thalovant-python-sdk#145) recorded: its release waits until every SDK has.
- `CHANGELOG.md`, `QUICK_FACTS.md`, `FAQ.md`, `AUDIT.md`.

Not changed: `VERSION`, `version.go`, `go.mod`.

Verification, on a pod of the test cluster (Go 1.26.9, linux/amd64, `CGO_ENABLED=0`), nothing on a laptop:

- `gofmt -l .` lists nothing; `go vet ./...` passes.
- `go test -count=1 ./...`: passes on the final tree in 143.8 s: 1528 tests and subtests passed, none failed, one skipped (`TestNoiseInteropAgainstLiveHub`, which needs a real hub).
- The two redirect tests against `transport.go` of `main` at `7cce07a`: all 138 cases of the first version fail (the redirect is followed). Against the first version of this change (`d683d01`), the 46 cases with an address that cannot be parsed fail (the error quotes it) and the other 138 pass.
- `check-sdk-parity.py --workspace <dir> --consumer thalovant-go-sdk` with the Python SDK at `cc20a98`: "acceptance records verified"; without the new digest it answers "one reference behind; re-review and record 8fffb9096b07".

Transparency Report: AI model Claude Fable 5.2 (Claude Code). Actions: read the code for the gap, wrote the change, the tests and these notes, and ran the tests on the cluster, at the owner's request. Oversight: reviewed through the pull request.

## 2027-01-02: a release waits for an approval

Why: in the other SDKs the registry step asks the owner first. Here the tag itself is the release, so any merge that touches the library published a version with nobody asked.

Changed: `.github/workflows/auto-release.yml`, job `release`, runs in the environment `release` (created the same day: approval by the owner, branch `main` only). The tests of that job run after the approval.

Not run: the next release is the first test.

Transparency Report: AI model Claude Opus 5.6 (Claude Code). Actions: changed the workflow, created the environment and wrote this entry, at the owner's request. Oversight: reviewed through the pull request.

## 2027-01-01 - No `ws://` to another machine without `AllowCleartext`; `ListClients`

Why: a security and parity review found that the WebSocket link took `ws://` for any host while the access key is part of the URL, and that the Python SDK's `list_clients` had no counterpart here.

Caveats first: nothing was compiled, vetted or tested. This machine may not build, so the Go code and its 18 tests are unproven until the pull request's CI runs. A `ws://` endpoint to another machine that worked yesterday is now refused: that is the point, and it breaks such a setup until it moves to `wss://` or sets `AllowCleartext`. `HubSession.Run` returns the refusal, so a program that ignores what `Run` returns is left without a link.

Changed:

- `transport_wss.go`: `WSSTransport.AllowCleartext`, `authorizedWSSURL` (refuses `ws://` off loopback), `isLoopbackHost` (new).
- `client.go`: `ClientOptions.AllowCleartext`, handed to the transport in `NewClientWithOptions`.
- `connections.go`: `ClientListOptions`, `ControlPlane.ListClients` (`GET /v1/clients`).
- Follow-up, same day, to match the other SDKs: `ErrCleartextRefused` (`errors.go`), returned at once by `HubSession.Run` (`session.go`) and not waited on by a question (`question.go`); `::ffff:127.0.0.1` is no longer loopback.
- Review finding, same day: `HTTP_PROXY` could still carry `ws://LOCALHOST`. A cleartext loopback dial now takes no proxy (`dialsLoopbackInClear`, `transport_wss.go`).
- `wss_cleartext_test.go` (15 tests) and `list_clients_test.go` (4 tests), both new.
- `contracts/sdk-parity.json`: new sha256 of `client.go`, `connections.go`, `errors.go`, `question.go`, `session.go`, `transport_wss.go` and `question_over_a_dropped_link_test.go` wherever they are evidence; the two test files added under `runtime` and `connection-kinds`, with a sentence each in the reason. No reference digest added: the Python SDK's own change is recorded when it is published.
- `CHANGELOG.md`, `README.md`, `QUICK_FACTS.md` (its version line said 0.17.4; `VERSION` is 0.17.20), `FAQ.md`, `AUDIT.md`, `SUGGESTIONS.md`.

Not changed: `VERSION`, `version.go`, `go.mod`. `ListClients` returns `map[string]any`, not a struct: the Python SDK returns the raw body and names none of its fields.

Verification:

- Run: `gofmt -l .` (lists nothing, so every file parses and is formatted); `sha256sum` of the nine evidence files against the record; `check-sdk-parity.py --workspace .. --consumer thalovant-go-sdk` with the Python SDK at `c2bbc97`: "SDK parity reference and thalovant-go-sdk acceptance records verified", before and after.
- Not run: `go build`, `go vet ./...`, `go test ./...` (no `-race` run either), `govulncheck`, the published-module smoke test, and any real hub. The parity check compares hashes; it says nothing about whether the tests pass. The contract's README wants the suites rerun before evidence is refreshed. Here the hashes were refreshed without that, so CI has to make up for it before merge.
- Read, not run: every existing test reaches its hub over `ws://127.0.0.1` (`httptest`, or a listener on `127.0.0.1`), so none should meet the refusal.

Transparency Report: AI models Claude Fable 5.2 and Claude Opus 5.6 (Claude Code). Actions: wrote the change, the tests and these notes, at the owner's request. Oversight: reviewed through the pull request.

## 2027-01-01 - The version commit is pushed by an app; main takes pull requests only

Why: since 2027-01-01 every default branch of the organisation refuses a direct push (rule "pull request required", after the intruder's pushes of 2026-12-31). Auto Release pushed its version commit to `main` with the workflow token, so every release would have stopped at that push.

Changed: `.github/workflows/auto-release.yml`, job `plan`. The commit is made as before and pushed with a GitHub App token (`actions/create-github-app-token`, pinned to a commit). The app's client id and key are the variable `VERSION_COMMIT_APP_CLIENT_ID` and the secret `VERSION_COMMIT_APP_PRIVATE_KEY` of the new environment `release-commit`, which hands them to runs on `main` only. The token is made only when there is a commit to push and is limited to this repository. The commit message ends with `[skip ci]`: an app's push starts workflows, the workflow token's did not, and the `release` job already tests that commit. The checkout no longer keeps the workflow token.

Not changed: what is released and when.

Verification: the workflow parses and its plan script compiles (checked on a cluster pod). Not run: Actions is off in this repository since 2026-12-31, and the environment has no key yet. The first release after both is the real test.

Transparency Report: AI model Claude Fable 5.2 (Claude Code). Actions: rewrote the push, wrote this entry. Oversight: the owner's decision of 2027-01-01 on who pushes the version commit; pull request review.

## 2026-12-26 - The WebSocket link pings its hub

Why: a hub that vanished while the computer stayed put was found out only by a question that failed. The Python, Rust and Kotlin SDKs already ping.

Changed: `ping.go` (new: `heardConn`, `keepAsking`), `transport_wss.go` (`connectGeneration`, `settleDialer`), `hub_link.go` (`settleConn.heard`), `ping_test.go` (new), `sent_means_accepted_test.go` (the test hub counts pings and can leave them unanswered). The times are those of the Python SDK (`WSS_HEARTBEAT_SECONDS`). No version change: the release workflow sets it on merge.

Verification, on loopback hubs with shortened times only: `gofmt`, `go vet ./...`, `go test -race ./...`, `check-sdk-parity.py --consumer thalovant-go-sdk`. The six new tests pass 5 times in a row under `-race`, and each part switched off (the ping, the give-up, what counts as heard, the busy reader, the end) makes one fail. CI on Windows found a fault in the first version: it compared times, and an answer within the same tick of the clock did not count, so a sound link was dropped. It counts reads now.

Transparency Report: AI model Claude Opus 5.6 (Claude Code). Actions: wrote the change, the tests and these notes. Oversight: task set by the owner; no line-by-line human review.

## 2026-12-26 - Python reference ebc9e9832711 recorded, no code change

Why: the second review of thalovant-python-sdk #139 changed its session code, so its reference moved from `48d83eb3103d`, which was never released, to `ebc9e9832711`. The two changes are the close of an old link, which `close()` now cancels itself, and a handler that is unsubscribed while an old link still closes. Neither is needed here: `Close` ends the context that the close of an old link runs in, and events of an old link are left out by its generation number.

Changed: `contracts/sdk-parity.json`, `QUICK_FACTS.md`. Verification: `check-sdk-parity.py --consumer thalovant-go-sdk` passes; no other test was run, for no code changed.

Transparency Report: AI model Claude Opus 5.6 (Claude Code). Actions: compared the two sessions, recorded the reference, wrote these notes. Oversight: task set by the owner; no line-by-line human review.

## 2026-12-26 - A session follows a sleep and a new network, and replies during a question

Limits first: only while `HubSession.Run` runs; a sleep of less than 20 seconds is not seen; a real sleep, a real change of network and a real hub were not tried.

Changed: `moves.go` (new: `moves`, `ownAddresses`), `session.go` (`Run`, `runWatching`, `watch`, `pause`, `leaveBehind`, `closeLeaving`, `retire`, `Reply`, `admitted`, `Close`, `LinkSupervisor.Moved`), `moves_test.go` (new), `contracts/sdk-parity.json`. Ported from the Python SDK (`docs/follow-the-computer-porting.md` there); the reply follows the Rust SDK 0.19.22, whose session has one gate too.

The parity record adds Python reference `48d83eb3103d`. No version change: the release workflow sets it on merge.

Verification, on a laptop and in-process fakes only: `gofmt`, `go vet ./...`, `go test -race ./...`, `check-sdk-parity.py --consumer thalovant-go-sdk`. The new tests pass 10 times in a row under `-race`, and 11 of 15 fail when a move is never told and a reply takes its turn as before. A process with a session was frozen for 25 seconds, twice: a new link 0.9 and 1.1 s after it woke up, of which 0.75 s is the settle window. With the old connection gone silent behind a proxy, the new link was up 1.2 to 2.6 s after the move (three runs).

After the automated review: `moves.go` (`keepLooking`, `next`), `session.go` (`runWatching`, `watch`, `pause`, `Reply`, `replyBeside`, `questionOut`, `closeClient`, `acquire`), `client.go` (`emitOwned`, `closeLink`), more tests in `moves_test.go`, and the notes: measured times instead of a promise, and when `Run` returns. What was fixed and what stays open is in `AUDIT.md`. Then `gofmt`, `go vet ./...` and `go test -race ./...` pass. The tests of the move and of the reply pass 10 times in a row under `-race`. Each of the seven new tests fails on the code before. The freeze was not measured again. One older test fails now and then: `TestASendOnALinkAlreadyProvenDoesNotWait/paired,_KK` dials again before its fake hub has kept the key of the first link. It failed once in two full runs; on a loaded processor it failed 36 times of 160 without this change and 29 of 160 with it. It is not changed here.

After the second review: `runWatching`, `replyBeside` and `moves.next`, each with a test that fails without it. The tests of the move, the reply and the close pass 5 times in a row under `-race`, then `go test -race ./...` passes.

Transparency Report: AI model Claude Opus 5.6 (Claude Code). Actions: wrote the change, the tests and these notes. Oversight: task set by the owner; no line-by-line human review.

## 2026-12-25 - One question, one deadline

Before: `HubSession.Ask` did not count the wait for the session's other calls or the first dial in `Timeout`; it closed a healthy link when a question had only waited too long; the 6 seconds a question may wait for a dropped link could be spent twice; and a question could be written after that window when another send held the connection. Now one deadline covers the call, one window covers the recovery, and a question still queued when its time ends is never written and leaves the link up.

Changed: `question.go` (`questionSend`, `admission`, `unsentError`), `client.go` (`askWithBudget`, `emit`, `runOwned`, `Close`, `linkProof`), `session.go` (`Ask`, `callWith`, `ensureWithin`, `ensureForQuestion`), `transport_wss.go` (`writeGeneration`), `transport_noise.go` (`sendRetiring`). New tests `question_deadline_test.go` and `question_send_test.go`, one more in `reply_deadline_test.go`. Two notes that said too much were corrected: `FAQ.md` on `Summary(true)`, and the reach of the intercom error filter (`CHANGELOG.md`, `AUDIT.md`, `contracts/sdk-parity.json`). `contracts/sdk-parity.json` records Python reference `6b71813d4c50` (thalovant-python-sdk #135).

Added after the first automated review and five older comments: the client goes on with the session's own deadline; `lockToSend` (`question.go`) covers the first lock of the HTTPS and MQTT transports too; the broker URL and secret-named metadata are redacted (`identity.go`, `control.go`, `redaction.go`); README example of a repeating announcement; limits on custom transports and on logged containers. Then the redaction and port cases of thalovant-python-sdk #135, compared with its function on 60,000 random strings: no difference.

Verification, in-process fakes only: `question_deadline_test.go` on 0.17.16: all 8 tests fail. With the change both new files pass under `-race`, and so do the existing question and reply-deadline tests. `gofmt`, `go vet`, `check-sdk-parity.py --consumer thalovant-go-sdk`. The whole suite runs in CI. Not tried against a real hub or on a device.

Transparency Report: AI model Claude Opus 5.6 (Claude Code). Actions: judged seventeen open review comments against `main`, wrote the changes, the tests and these notes. Oversight: delegated task; CI and automated review on the PR; no line-by-line human review before the pull request was opened.

## 2026-12-24 - A send that returns means the hub kept the connection

Before: a fire-and-forget send returned `nil` once its frame was written. After a first-contact (XX) handshake that is before the hub has accepted this client's key, so a send on a link the hub then closed was reported sent and lost, and `Client.Healthcheck()` reported the link up. Now each send writes its frame once and waits for the first of: a frame from the hub, the link still open 750 ms after the handshake, or the close. A refusal is returned as `*ClientKeyRejectedError` or `ErrHubRefused`.

Changed: new `hub_link.go` (`hubLink`: one verdict per connection; `settleConn`: the reading goroutine ends the settle window; `Client.publish`, `Client.confirmSent`, `Client.HealthcheckContext`), `transport_wss.go` (a link per connection, the verdict given by `recordReadFailure`, the dial wrapped in `settleDialer`), `client.go` (`Emit`, `Healthcheck`), `hive.go` (`sendHive`). New tests `sent_means_accepted_test.go` and `hub_link_test.go`. `contracts/sdk-parity.json` records Python reference `afabee10879a` and the new evidence hashes. `CHANGELOG.md`, `README.md`, `FAQ.md`, `QUICK_FACTS.md`, `AUDIT.md`, `SUGGESTIONS.md`.

Verification: `sent_means_accepted_test.go` on 0.17.15 (`20bdb64`): 37 to 39 of 45 cases fail. With the fix: both new files pass under `-race`, and so do the test files that use the WebSocket transport, the client and the session. Replacing the reader's part by a plain timer makes the three "reader kept from running" cases fail, as they should. `gofmt`, `go vet`, `check-sdk-parity.py --consumer thalovant-go-sdk`. The whole suite on Linux, macOS and Windows runs in CI. After the automated review, three more faults were fixed, each with a test that fails without its fix: a hub that pings kept the first send waiting until `ErrTimeout`; a drop read before the caller's `Close` was reported as sent; `HealthcheckContext` gave no error for a refused link dialled under the check. Not tried against a real hub or on a device: every test uses a loopback hub in the test process.

One existing test was given room: `TestAskGraceOutlastsWriteRetirement` (`reply_deadline_test.go`) failed in 4 of the 7 macOS CI runs of this change. Its answer arrived 5 ms before the ask next looked at the link, less than timers are late on a busy runner; on unchanged 0.17.15 it fails 20 times of 20 when the answer is 7 ms later. Its timeout went from 200 ms to 100 ms, which leaves 105 ms. No SDK code is involved, and nothing this change touches is on that test's path.

Transparency Report: AI model Claude Fable 5.2 (Claude Code). Actions: read the Python porting brief, reproduced the fault on main with a new test, wrote the implementation, the tests and these notes. Oversight: task given by a maintainer; CI on the PR; no line-by-line human review before the pull request was opened.

## 2026-12-17: records Python reference 3518b4993cd9

Changed: `contracts/sdk-parity.json` only. In the Python SDK a connection attempt no longer holds the session's lock, so a redial that hangs blocks neither later questions nor `close()` (thalovant-python-sdk #131). Read, not reproduced: `HubSession.Warm` holds `gate` across `ensure`, and `Close(ctx)` waits for the gate until its context ends; a question's own dial is bounded by its context (`session.go`). No code change in this entry; it is listed for a follow-up.

Verification: `check-sdk-parity.py --workspace` with all eight consumers; CI.

Transparency Report: AI model Claude Sonnet 5.5 (Claude Code). Actions: read the reference change and this SDK's session, appended the digest, this entry. Oversight: task set by the owner; CI; no line-by-line human review.

## 2026-12-17 - A question waits for a connection that dropped

Before: a question asked while the link was down for a second or two (a hub restart, a wifi roam), or whose link died before its first byte went out, failed at once and was lost. Now `Client.AskWithOptions()` (`client.go`, `question.go`) and `HubSession.Ask()` (`session.go`) wait for the link, at most 6 s, and send it then. Nothing is sent again once any byte of it may have been written: the hub does not deduplicate by request id, and a second copy could switch a light twice or set two timers.

Verification: `question_over_a_dropped_link_test.go` cuts a real local connection (down for a while, dead before the first byte, dead after the question arrived, never back), plus the full test suite. `contracts/sdk-parity.json` records Python reference `74308d18b1bf` and the new evidence hashes. Not tried against a production hub or on a device.

Transparency Report: AI model Claude Sonnet 5.5 (Claude Code). Actions: implementation, tests and these notes. Oversight: task delegated by the owner; CI on the PR; no line-by-line human review before merge.

## 2026-12-15: `defaultPort` spelling

Changed: `identity.go` (`IdentityFromMap`), `parity_0_14_2_test.go` (`TestDefaultPortIs5679AndEverySpellingIsRead`), `VERSION`/`version.go` 0.17.12, `contracts/sdk-parity.json`, `CHANGELOG.md`.

Verification: `go test -count=1 -p 4 ./...`, `go vet`, `gofmt`, `check-sdk-parity.py --release`.

Transparency Report: AI model Claude Sonnet 5.5 (Claude Code). Actions: added the alias and its test, wrote the notes. Oversight: decision confirmed by the owner; PR review and CI.

## 2026-12-15: `https:user:pw@host` kept its password in redacted output

Changed: `urlPrefix`/`userinfoSpan` in `redaction.go`, parity_0_14_2_test.go, `contracts/sdk-parity.json` (evidence digests and the Python reference `1e106dbdbdbb`), `CHANGELOG.md`, `AUDIT.md`. A special scheme needs no slash for URL readers, so the password stayed; it is now removed. A non-special scheme still needs a slash.

Verification: the new test cases pass with the rest of the suite; `check-sdk-parity.py --consumer thalovant-go-sdk` verifies against the Python branch of #128.

Transparency Report: AI model Claude Sonnet 5.5 (Claude Code). Actions: ported the Python pattern change, wrote the tests, refreshed the parity record and notes. Oversight: PR review and CI; not merged by the agent before checks pass.

## 2026-12-14 — Redaction by scheme, from the original text (0.17.10 by the release workflow)

CodeRabbit on thalovant-rust-sdk #108 found two gaps in the shared redaction approach; this SDK had both. `redactURLUserinfo` (`redaction.go`) now finds the userinfo with `userinfoSpan` (a scheme-aware authority: a backslash is a boundary only for special schemes) and, for the retry without tabs and newlines, cuts from the original text (a byte-offset map). New cases in `parity_0_14_2_test.go` (`redactionCases`, which also drive the bootstrap-summary test). `contracts/sdk-parity.json` carries the new hashes.

Verification: `go test -count=1 -p 4 ./...` passes; `gofmt` and `go vet` are clean; `check-sdk-parity.py --consumer thalovant-go-sdk` verifies.

Transparency Report: AI model Claude Sonnet 5.5; actions: wrote the change and its tests, updated the parity file and docs; oversight: PR review and CI.


## 2026-12-15 - Records Python reference 2638e2de626f

thalovant-python-sdk#127 fixed `repr(ThalovantIdentity)` printing `user:password@` from `default_master` and `_redact_credentials` missing `https:/user:pw@host` and `https:\\user:pw@host`. Re-reviewed here: the identity's printed form redacts `default_master`, and its URL redaction cuts userinfo from `scheme://`, `https:/user:pw@host` and `https:\\user:pw@host` (run on the real function). Not covered: `https:user:pw@host`, a special scheme with no slash, which URL parsers read as `https://user:pw@host`; the same gap is in Python 0.14.2 and the Node SDK covers it. No code changed; `contracts/sdk-parity.json` records the new reference digest so Python's release gate can pass.

Verification: `check-sdk-parity.py --workspace . --release` over all eight local consumers: "SDK parity reference and all consumers acceptance records verified". Tests of this SDK were not run for this change (no code touched).

Transparency Report: AI model Claude Sonnet 5.5 (Claude Code). Actions: read this SDK's identity printing and URL redaction, recorded the digest. Oversight: none yet; PR review pending, not merged by the agent.

## 2026-12-14 — Parity with Python 0.14.2 (reference digest `1c4d9d53a07d`); version 0.17.9 by the release workflow

Ported `docs/0.14.2-porting.md` and Python #124/#126 (Python `4c1bf61`; `contracts/sdk-parity.json` "reference" read from `origin/main` first, it had not moved). Of the six items, five were missing and one was there: `detail` falls back to `message` (`errors.go` `problemFields`), `fields` with an empty top list winning (`problemFieldNames`), intercom errors drop `input`/`ctx` at any depth (`control.go` `apiErrorForRoute`, used by `request`, `controlInto`, `controlIntoHeader`), the native sign-in callback's default port (`native_auth.go` `sameTarget`) and `user:password@` redaction that keeps the host as written (`redaction.go` `redactURLUserinfo`, now also behind `redactEndpointCredentials` and `Identity.Summary`'s `default_master`). Follow-up the same day (coordinator request): `Identity.String` redacts `DefaultMaster` (`identity.go`), and the lenient URL spellings were tested against `net/url.Parse` (only an upper-case scheme reads userinfo; covered). Already there: an unreachable API keeps no transport cause (`apiUnreachableError`); a test was added. `testdata/api-error-vectors.json` re-vendored byte for byte; `contracts/sdk-parity.json` acknowledges the new digest with refreshed hashes; `contracts/conformance-results.json` regenerated with `THALOVANT_CONFORMANCE_OUT`. `VERSION` and `version.go` are left to the Auto Release workflow, as for 0.17.7.

Verification: `gofmt -l .` empty; `go vet ./...` clean; `go test -count=1 -p 4 ./...` passed (97 s, Go 1.26.11 linux/amd64). `python3 -I scripts/check-sdk-parity.py --workspace <scratch> --consumer thalovant-go-sdk`, run from a `git archive` of Python `origin/main` (`4c1bf61`), printed "SDK parity reference and thalovant-go-sdk acceptance records verified". Not verified against a live API or on Windows and macOS (CI).

Transparency Report: AI model Claude Sonnet 5.5. Actions: read the porting note, the Node worked example (thalovant-node-sdk PR 123) and the Go code; wrote the six changes, `parity_0_14_2_test.go`, the vector and `fields` test changes, the parity record and these notes. Oversight: none yet; PR review and CI pending.

## 2026-12-14 - `Identity.String` redacts `DefaultMaster`; the redaction reads lenient spellings

`Identity.String` (and `GoString`, `%v`) printed `DefaultMaster` as stored; it now goes through `redactURLUserinfo`.
The authority pattern (`redaction.go`) allows leading whitespace and one slash or backslashes after the scheme, and a
copy without tabs and newlines is tried too: the gaps CodeRabbit found in the Node and .NET ports of the same change.

Verification: `go test -count=1 -p 4 ./...` passes; new cases for leading space and tab, one slash, backslashes, a tab in
the scheme and a newline before `@`; `contracts/sdk-parity.json` hashes recomputed; Python's `check-sdk-parity.py
--consumer thalovant-go-sdk` (python main) prints "verified".

### Transparency Report

- **AI Model**: Claude Opus 5.5 (`claude-opus-5-5`) in Claude Code.
- **Actions Taken**: finished the porting agent's uncommitted `Identity.String` change (it stopped at its usage limit),
  widened the pattern, added the tab handling and the tests, refreshed the parity hashes.
- **Oversight**: the owner asked to continue with the Go fix.

## 2026-12-14 — CodeRabbit review of PR 106: value-form `APIError` and an object `detail`'s own echo

Changed: `errors.go` `APIError.Format` now has a value receiver; `withoutEchoedInputs` writes `[omitted]` for the `input` and `ctx` of an object `detail` itself. Why: CodeRabbit showed `%#v` and `%d` of an `APIError` value (and of a struct holding one) still walked the fields to `Problem`, and an object `detail` that is one validation entry kept its echo in `json.Marshal`. Trade-off: `%#v` of a nil `*APIError` is now `<nil>` (fmt answers a nil pointer whose method has a value receiver); `(*APIError)(nil).GoString()` still returns `(*thalovant.APIError)(nil)`. Tests: `api_error_privacy_test.go` (four value and field forms, nil under four verbs, the object-detail case), `api_error_vectors_test.go` (nil `%#v`). `contracts/sdk-parity.json` carries the new hashes of `errors.go` and both test files.

Verification: `gofmt -l .` empty; `go vet ./...` clean; `go test -p 4 ./...` passed (113 s). Not verified against a live API.

Transparency Report: AI model Claude Opus 5.5. Actions: checked both CodeRabbit findings against the code, changed the receiver and the object-detail scrub, added the tests, refreshed the parity hashes and these notes. Oversight: none yet; PR review pending.

## 2026-12-14 — Parity audit; `*APIError` prints no echoed words; `GetProfile` (0.17.7)

Audited this SDK against the Python reference (`origin/main` `2d5a1bc`, digest `e1c20e173380`), the Rust SDK (`40ef4fa`) and thalovant-api (`8b37b8c`). The local clone was at 0.10.4 (2026-09-21) and GitHub at 0.17.6, so the clone was the gap. `check-sdk-parity.py --consumer thalovant-go-sdk` verified every capability with nothing planned. The workspace report is `SmartGic/audit/SDK_PARITY_2026-12-14.md`.

Changed: `errors.go` (`(*APIError).Format`, `APIError.String`, `APIError.MarshalJSON`, `withoutEchoedInputs`) and `control.go` (`GetProfile`). Why: a probe showed `%d`, `%x`, an `APIError` value, `json.Marshal` and `slog` of a nested error printing `Problem`, whose 422 validation entries carry the request as sent (`input`, `ctx`). That is a person's words on every route outside the API's no-echo list. `GetProfile` is the one Python route (`get_profile`) this SDK did not call. `Problem` itself still keeps `input`/`ctx`, because the shared `api-error-vectors.json` require it. Scrubbing it starts in the reference (`SUGGESTIONS.md`). `VERSION` is left to the Auto Release workflow (0.17.7). `contracts/sdk-parity.json` has the new hashes of `errors.go` and `control.go` in every capability that binds them, and `api_error_privacy_test.go` as test evidence for `api-errors` and `control`. The README, QUICK_FACTS, FAQ, AUDIT, SUGGESTIONS and CHANGELOG are updated. The `docs.thalovant.com` Go page is not.

Verification: `gofmt -l .` empty; `go vet ./...` clean. `go test -count=1 -timeout 25m ./...` passed (537 tests listed, 7 new in `api_error_privacy_test.go`). A first run with the default 10-minute timeout timed out in `TestHomeRequestAnsweredOverWSSAlongTheWayItCame` at a load average near 100 from other work. Run alone, that test passed in 2 s, and the rerun passed in 164 s. `-race` was not run because of the load. `check-sdk-parity.py --workspace … --consumer thalovant-go-sdk` verified. Not verified against a live API.

Transparency Report: AI model Claude Opus 5.5. Actions: ran the parity gate and a route-by-route comparison, probed the printed forms of `*APIError`, wrote `Format`/`String`/`MarshalJSON`, `GetProfile` and `api_error_privacy_test.go`, refreshed the parity evidence and updated the docs. Oversight: none yet; PR review pending, not merged.

## 2026-11-15 — Secrets no longer print (0.17.2)

Validated the published 0.17.1 module from the registry against a local mock of the connector flow (`CreateClientIdentity` with `ConnectionType: connector` and `Spec{"connectors": [...]}`) and printed the result under every `fmt` verb. `Identity.String` already redacted `%v`/`%+v`/`%s`, but: `fmt.Sprintf("%v", result)` printed the access key and password through `result.Client["initial_identify"]` (`control.go` `CreateClientIdentity`); `%#v` and `%d` of `Identity`, `MqttBrokerCredentials` and `ControlPlane` printed the fields (only `String` was defined, so `%#v` and non-string verbs fell through to the struct printer); `log/slog`'s JSON handler marshalled `Identity` with its secrets; `json.Marshal(result)` carried them; `Summary(false)` kept `user:password@` in `selected_endpoint`.

Fix: new `redaction.go` adds `GoString`, `Format` and `LogValue` to the secret-bearing types and `String`/`GoString`/`Format`/`LogValue`/`MarshalJSON` to `BootstrapIdentityResult` (built on `redactBootstrapSecrets`, so the raw maps are redacted); `NativeSignIn` and `ClientContextOptions` get the same, as their state, verifier and auth token were printable; `Summary(false)` runs `redactEndpointCredentials`. `contracts/sdk-parity.json` has the new `control.go` hash in the eight capabilities that bind it (the change is outside the error path; tests for each pass). `VERSION` is left to the Auto Release workflow (0.17.2).

Tests: `redaction_test.go` (every type under nine verbs, nested in slices and maps, slog JSON and text, result JSON, identity JSON still carries secrets, data still reachable). Verification: `gofmt -l .` empty, `go vet ./...` clean, `go test -count=1 ./...` all passed; `check-sdk-parity.py --consumer thalovant-go-sdk` verified. Not verified against a live API.

Transparency Report: AI model Claude Sonnet 5.5; actions: ran the published module against a mock, found the leaks, wrote `redaction.go`, `redaction_test.go`, the `Summary` change and the docs; oversight: PR review and CI only, no manual run beyond the tests.

## 2026-11-14 — connector-connections (0.17.0; Python digest `8687c8429e28`)

Ported the `connector-connections` capability from thalovant-python-sdk 0.13.0 (depends on thalovant-api #521, not deployed; additive and safe against the old API): `connections.go` (`ConnectionTypeConnector`, `Serves`, `ServesWarning`, replay detection, secret scrub), `control.go` (`CreateClientIdentity` reads the create's response headers, returns `*CredentialsNotReplayedError` on a replay and `*ConnectionTypeUnavailableError` on `connection_type_unavailable`; `BootstrapIdentityResult.Replayed`), `errors.go` (six sentinels, `ConnectionCode*`, accessors `Known`, `LinkClientID`, `Links`, `Settings`, status-and-code matching in `refusal()`), `connector_connections_test.go` (15 tests mirroring the reference's cases), `VERSION`/`version.go` to 0.17.0 (0.16.0 is published), the parity record. Verification: `gofmt -l .` empty, `go vet ./...` clean, `go test -count=1 ./...` 521 passed, 0 failed, 1 skipped (`TestNoiseInteropAgainstLiveHub`), 15 more than before; parity check verified. Not verified against a live API.

Transparency Report: AI model Claude Sonnet 5.5; actions: ported the connector-connections behaviour, tests and parity record from the Python reference; oversight: none yet, review pending.

## 2026-11-12 — Intercom review fixes, round 2 (CodeRabbit PR 92; Python digest `a0722fec2c54`)

**Code**: `refusal()` (`errors.go`) matches an intercom code before the generic 403 "Insufficient scopes" refusal, so `errors.Is(err, ErrUrgentScopeRequired)` is true for a 403 that carries both (it is still an `ErrAuth`); `Announce` (`intercom.go`) returns the partly decoded announcement (its `ID` when the answer named one) with the "unexpected announcement shape" error instead of an empty one, so a caller can read the accepted announcement with `GetAnnouncement` before sending again. **Docs**: the README example checks the error and an empty list, and picks a speaker with `CanPlay`; it cancels only after a successful `Announce`; the FAQ says to create the key before the first call and reuse that exact key (with `Wait` false, which makes no status read), that a `failed` record is not proof nothing was spoken, and that `errors.Is(err, ErrIntercomDisabled)` also matches the platform and unavailable kinds (check those first); the constant-key paragraph names both outcomes; `CancelAnnouncement` is documented as open to the owner, a manager, a plain member, an administrator and an impersonated session (`thalovant-api` `app/routes/intercom.py` `cancel_announcement`); `ErrTooManyTargets` says naming the same room or group does not help. **One suggestion declined**: the review asked to remove "`intercom:send` implies `intercom:read`" (Node PR 112 comment; the same text is in each README), but the API grants it (`thalovant-api` `app/auth/utils.py:232` `expand_granted_scopes`, applied to every token at `app/auth/deps.py:236`; `CONSOLE_API_NOTES.md` 9.1), so the opposite statements ("`wait` needs `intercom:read` as well", "a send-only token fails the first poll") were the defect and were removed everywhere in this repo.

Tests: `TestIntercomAnAnswerWithAnIDButNoStatusKeepsTheID` and `TestIntercomTheUrgentScopeCodeBeatsTheGenericInsufficientScopesRefusal` (`intercom_test.go`). Verification: `go test ./...` (Go 1.26, linux/amd64: 506 top-level tests, 505 passed, 0 failed, 1 skipped (`TestNoiseInteropAgainstLiveHub`, needs a live hub); two of them are new), `go vet ./...`, `gofmt -l .` clean; `scripts/check-sdk-parity.py` against the Python reference (digest `a0722fec2c54`).

Transparency Report: AI model Claude Sonnet 5.5; actions: fixed the review findings, verified the scope and cancel rules against the API source, added tests, refreshed the parity record; oversight: none yet, review pending.

## 2026-11-11 — Intercom final API (platform security review; Python digest `69badc4fb072`)

Ported the reference's final-API round (thalovant-python-sdk, `src/thalovant/intercom.py`, `docs/intercom-porting.md`). `intercom.go`: scope constants (`IntercomUrgentScope` beside read and send), `IntercomSpeaker.Kind`/`CanPlay`/`PolicySynced` with the API's defaults (`UnmarshalJSON`), `IntercomSpeakerList` (`ListIntercomSpeakers` now returns it: a signature change on an unreleased branch), `IntercomDelivery.Detail` and `KnownDeliveryDetail`, `Announcement.Replayed` read from `Idempotency-Replayed` by `controlIntoHeader` and kept after `Wait`, `IntercomUnavailablePlatform` and the other reason constants, the `IntercomCode*` problem-code constants, and the API's validation: `AnnouncementText` (no `<` `>`, categories Cc/Cf/Cs/Co/Zl/Zp except U+200C/U+200D, invalid UTF-8, no echo), every target list at most 50 names of 1-64 characters, `Lang` pattern, `validIdempotencyKey` (128 printable ASCII), `validIntercomTimezone` (`time.LoadLocation` with a shape-only fallback probed with `America/New_York`) and the DND rule (enabled needs a zone and `Start != End`). `errors.go`: sentinels for the 13 new codes with the reference's hierarchy (`ErrUrgentScopeRequired` is an `ErrAuth`, `ErrUrgentBusy` an `ErrRateLimited`, `ErrIntercomUnavailable` and `ErrIntercomPlatformDisabled` kinds of `ErrIntercomDisabled`), accessors `AnnouncementStatus`, `Reason`, `UrgentScope`, `SpeakerKind`, `NotSpeakers`, `Matched`, `RefusedClientRefs`, and `refusal()` deciding the intercom codes by code whatever the status. Deviations from the reference: no NFC normalisation (`golang.org/x/text` is not a dependency; `AUDIT.md`), `Detail` is `""` where Python has `None`, DND and speaker updates are closed structs so there are no unknown keys to refuse. `VERSION` stays 0.16.0 (unreleased; the convention bumps once per release). Docs: README, QUICK_FACTS, FAQ, AUDIT, SUGGESTIONS, CHANGELOG; `intercom:urgent` and what `delivered` means are said everywhere the scopes and statuses are; examples keep a fresh `thalovant.NewRequestID()` key.

Verification: `gofmt -l .` empty; `go vet ./...` clean, also with `GOOS=windows` and `GOOS=darwin`; `go test -count=1 ./...` (Go 1.26, linux/amd64): 504 top-level tests, 503 passed, 0 failed, 1 skipped (`TestNoiseInteropAgainstLiveHub`, needs a live hub), 45 more than before this round (`intercom_test.go`). `-race` was not run: the machine was under a load average above 50 from other work. `contracts/sdk-parity.json` acknowledges `69badc4fb072703e675ce50ae3a09765bf49cbf65efcc2fef5befb46f2b32a8c` and the evidence hashes of `intercom.go`, `errors.go` and `intercom_test.go` were refreshed after the final test run; `check-sdk-parity.py --workspace /tmp/ic-work --consumer thalovant-go-sdk` passes. Not verified against a live API.

Transparency Report: AI model Claude Sonnet 5.5; actions: ported the final intercom API from the Python reference to Go (code, tests, docs, parity record); oversight: none yet, review pending.

## 2026-11-11 — Intercom amendment 2 (client-side security review, contract section J)

Added `ControlPlane.CancelAnnouncement` (`POST .../announcements/{id}/cancel`), `Announcement.HubConfirmed` (`*bool`, tolerant decoding through `UnmarshalJSON`), `AnnouncementCancelled`, `ErrNotCancellable` (409 `not_cancellable`) and `APIError.AnnouncementID()` for the 502 (`errors.go`). `validIntercomID` (`intercom.go`) refuses `.`, `..`, empty ids and ids holding `/`, `?`, `#`, a backslash or a control character before any request, for hub, client and announcement ids (review L1). `AnnounceOptions` now implements `String`, `GoString`, `Format` and `slog.LogValuer` so the text never prints (review L4). The SDK sets no request timeout, so the announce timeout item needs no code; the docs say to give `Announce` at least 20 s (review M2). Docs: every example uses a fresh `thalovant.NewRequestID()` key; README, FAQ and QUICK_FACTS say that the same key replays the stored result and never re-sends, that a replayed `failed` stays `failed`, that a deliberate second send needs a new key, and to read the announcement after a 502 (review H3); the wording no longer says "nothing listens" or "stops every announcement at once" (J7). Tests (`intercom_test.go`): cancel route/body/scope/409, `HubConfirmed`, `AnnouncementID`, unsafe ids on every call, a replayed failed announcement, redaction under every verb and slog, and a docs guard. Verification: `gofmt`, `go vet`, `go test ./...`, `scripts/check-sdk-parity.py --consumer thalovant-go-sdk`. Not done (not in section J): L5, L6, a `Replayed` field (`SUGGESTIONS.md`, `AUDIT.md`).

Transparency Report: AI model Claude Sonnet 5.5; actions: implemented contract section J for the Go SDK (code, tests, docs, parity record); oversight: none yet, review pending.

## 2026-11-11 — intercom review fixes (CodeRabbit, PR 92; Python digest `66bfb1ac5879`)

`Announce` rejects a negative `WaitTimeout` or `PollInterval` before the POST (zero stays "the default"); each poll runs under a context bounded by the time left (`context.WithDeadline`), no read starts once the sleep used the deadline, a read cut by the deadline returns the latest `sending` answer, and a poll that fails for another reason returns the last accepted `Announcement` with the error instead of an empty one. `IntercomDNDUpdate.Enabled` is a required `*bool`: the API replaces the whole DND object and stores a missing `enabled` as false (`app/schemas/intercom.py`, `Dnd`), so making it optional would not preserve the stored value; a nil is refused. README: the example lists the speakers, addresses the speaker by its `ClientID` and sets its room before targeting it. Docs: `Wait` needs `intercom:read` too, a poll can fail after the POST (reuse the idempotency key), `ErrPlan` is 402 and 403 `plan_limit`, and `ErrHubUnreachable` no longer says a retry is safe. Verification: `gofmt`, `go vet ./...`, `go test -race -count=1 ./...`, parity check against the Python reference.

Transparency Report: AI model Claude Sonnet 5.5; actions: fixed the review findings, added tests, refreshed the parity record; oversight: none yet, review pending.

## 2026-11-11 — intercom (0.16.0)

Ported the `intercom` capability from thalovant-python-sdk 0.12.0 (digest `690784dbb9af`, since moved to `66bfb1ac5879`): `intercom.go`, seven `ControlPlane` methods, three error kinds in `errors.go`, `intercom_test.go` (loopback fake API), `VERSION`/`version.go` to 0.16.0, the parity record, README, QUICK_FACTS, FAQ, AUDIT and CHANGELOG. The `errors.go` evidence hash of the other capabilities was refreshed after `go test ./...` passed: the change is additive.

Transparency Report: AI model Claude Sonnet 5.5; actions: wrote the module, methods, tests, docs and parity record from the contract and the Python reference; oversight: none yet, review pending.

## 2026-11-08 — second review of #90 (final-contract commit 291b49b)

CodeRabbit opened nine threads on the final-contract commit. Seven are fixed, two are answered as the cross-SDK contract and reported to the rollout lead. Nothing the 119 shared vectors decide changed: the recorded conformance file is byte-identical to the committed one, and equal to the reference's.

- **Fixed:** redaction is a `secretScrubber` built once per answer with no regular expression, linear per value, and a refused answer over 1 MiB or with more than 64 distinct tokens is omitted rather than echoed; a token that carries `[redacted]` is matched whole (a match is skipped only when it lies wholly inside an existing marker); an oversized `HEAD` gets its 400 without a body; `BrowserLoginFailedError` documents `access_denied` sent with another error; two listener tests close their listener on an early failure; the parity reason says 119 cases; the README says no scopes leaves `scope` to the API's default.
- **Answered as the contract:** hexadecimal hosts (`0x100000000`) stay usable, as the reference's `_real_host` has them, and the ahead-of-reference capability is the rollout order the contract sets, gated by the Python checker in the Python repository.
- **Parity:** evidence refreshed only for the changed files (`browser_login.go`, `loopback.go`, `browser_login_test.go` in `browser-login`); `control.go` and the reference digests are unchanged.
- **Verification:** `gofmt -l .` empty; `go vet ./...` clean for linux, windows and darwin; `THALOVANT_CONFORMANCE_OUT=... go test -race -count=1 -timeout=5m -v ./...`: 448 top-level tests pass, 0 fail, 1 skipped (`TestNoiseInteropAgainstLiveHub`), no data race; the 119 recorded `browser-login-vectors.json` digests equal the reference's; `check-sdk-parity.py --consumer thalovant-go-sdk` verified against the reference's `main` (44b6e2b) and against 39e31d8. Each fix's test fails with the fix reverted.

Transparency Report. AI Model: Claude Opus 5.5 (claude-opus-5-5). Actions Taken: read each thread against the code, the final reference and its brief; wrote the fixes and six tests; checked each test against a reverted fix; replied on and resolved every thread. Oversight: the rollout lead asked for the round and decides on the two contract items; hosted CI runs on the pull request. Not merged, tagged or released.

## 2026-11-08 — browser sign-in against the final reference (Python 39e31d8)

The producer (thalovant/thalovant-python-sdk#113) is final at 39e31d8, reference digest `6dfb3bb31ac7590591febef1c4d8372984ca6cdad4700381f869db30c38452df`. This ports every row of its porting brief's "What changed since 49744ee385bf" table.

- **Vectors:** `testdata/browser-login-vectors.json` re-vendored byte for byte (sha256 `b0c73f808c4f26328c27dd4d04eebfbbc3e7c0c81b8d63a666f63737d0259e73`, 119 cases). All 119 run and are recorded; each digest equals the reference's `contracts/conformance-results.json`, the 98 cases of the first round record exactly what they did, and no other vector file's results moved.
- **Ported:** (1) no control-plane request off the API's origin (`sendRequest`, `control.go`); (2) `token_endpoint` without a colon and with whole escapes only; (3) `authorization_endpoint` on port 1-65535 with a host, as written, that is a bracketed IPv6 address, IPv4 or ASCII labels (`dashboardHost`); (4) only RFC 6749's seven codes kept from a callback (`oauthErrors`, `loopback.go`); (5) only a missing device name gets the default: `DeviceName` is now `*string` on both options (unreleased API, so nothing breaks); (6) no 60-second bound on the accepted tab; (7) HEAD answers without a body; (8) one-pass, longest-first redaction before formatting, never inside `[redacted]`; (9) every answered connection drained (write side shut, at most 2 s / 1 MiB) before it closes; (10) the "delivers nothing to the sender" wording in the README, CHANGELOG and package comment. `sendNoReplay` stays. Rows 6-9 have unit tests mirroring the Python tests the brief names; rows 1-5 and 7-9 were each checked by reverting the fix and seeing its test fail (row 6 cannot be, in the reference either).
- **Parity:** `reference_digests` keeps `57c7e71f6456…` and replaces the interim `49744ee385bf…` with `6dfb3bb31ac7…`. Evidence refreshed for the files that changed: the `browser-login` entry (`browser_login.go`, `loopback.go`, `control.go`, both test files, the vectors) and `control.go` in `api-errors`, `chat-apps`, `connection-admission`, `connection-kinds`, `control` and `device-login`, whose tests and vectors pass unchanged with the origin check.
- **Verification:** `gofmt -l .` empty; `go vet ./...` clean for linux, windows and darwin; `go test -race -count=1 -timeout=5m -v ./...`: 443 top-level tests pass, 0 fail, 1 skipped (`TestNoiseInteropAgainstLiveHub`), no data race; `check-sdk-parity.py --consumer thalovant-go-sdk` verified against the reference's `main` (44b6e2b) and against 39e31d8.

Transparency Report. AI Model: Claude Opus 5.5 (claude-opus-5-5). Actions Taken: read the brief's change table and the reference's diff since e3999cb (`native_auth.py`, `_loopback.py`, `control.py`, its tests); ported each row and wrote the mirroring tests; re-vendored the vectors and re-recorded them; refreshed the evidence of the changed files; updated these records. Oversight: the rollout lead sent the final reference and the rows to port and merges; hosted CI runs on the pull request. Not merged, tagged or released.

## 2026-11-08 — review of #90 (browser sign-in)

CodeRabbit left 14 threads on #90. Twelve are fixed, each with a test that fails when the fix is reverted (checked one by one); two are answered on their threads and left as the reference and the porting brief have them. Nothing a shared vector decides changed: all 98 recorded `browser-login-vectors.json` digests, and every other recorded result, are identical to the committed ones.

- **Fixed:** the exchange is sent at most once (`sendNoReplay` in `control.go`, no `GetBody`, since HTTP/2 replays a written body after a peer `PROTOCOL_ERROR`); a refused exchange's body is redacted after decoding and before its display line is cut, including any `access_token`, `refresh_token` or `id_token` it carries (`redactExchangeAnswer`); a consent-page `error` carrying the state is not repeated in `Code`; a ctx done by the time `Prompt` returns opens nothing; the listener handles at most 64 connections at once; an authorization endpoint on port 0, a token endpoint with a malformed escape, and a `[]string` method list are handled; the goroutine guarantee, the incomplete-head note and the printing rule are corrected in the doc comments, CHANGELOG, README and FAQ.
- **Answered, not changed:** the accepted tab's 60-second wait (the porting brief bounds it; reported to the rollout lead), and `Prompt` on the calling goroutine (the reference calls its prompt synchronously, as the print it replaces).
- **Live check:** API #501 is deployed. `GET https://api.thalovant.com/v1/auth/native/config` answered 200 with `authorization_endpoint` `https://dash.thalovant.com/authorize`, `token_endpoint` `/v1/auth/native/token`, `sdk_client_id` `thalovant-sdk` and `["S256"]`; `ParseNativeSignInConfig` accepts it, and a `BrowserLogin` against it with nothing opened built the consent URL on a loopback redirect and expired after 1 s as it should, holding no token.
- **Parity:** `browser-login` evidence and the `control.go` hash in the six capabilities that list it refreshed from the files the passing run tested; the reference digests are unchanged (`57c7e71f6456…`, `49744ee385bf…`), pending the producer's final one.
- **Verification:** `gofmt -l .` empty; `go vet ./...` clean for linux, windows and darwin; `go test -race -count=1 -timeout=5m -v ./...`: 433 top-level tests pass, 0 fail, 1 skipped (`TestNoiseInteropAgainstLiveHub`), no data race; `check-sdk-parity.py --consumer thalovant-go-sdk` verified against the reference's `main` (44b6e2b) and PR head (e3999cb).

Transparency Report. AI Model: Claude Opus 5.5 (claude-opus-5-5). Actions Taken: read each thread against the code, the Go 1.26 transport source and the porting brief; wrote the fixes and seven tests; checked each test against a reverted fix; ran the live configuration check; replied on and resolved every thread. Oversight: the rollout lead asked for the review round and decides on the two contract items; hosted CI runs on the pull request. Not merged, tagged or released.

## 2026-11-08 — browser sign-in (0.15.0)

Ports the Python SDK's browser sign-in (thalovant/thalovant-python-sdk#113 at e3999cb, porting brief `docs/browser-login-porting.md`): the authorization code grant with PKCE on a loopback redirect, and the auto/browser/device chooser. The owner's goal is that a sign-in can be approved only by whoever started it; a device code can be typed in anywhere, while with a loopback redirect a link or code sent to someone on another computer delivers nothing to the sender. Device login is unchanged and is the fallback.

- **Added:** `browser_login.go` (`BrowserLogin`, `InteractiveLogin`, `LoginMethod`, the options, `NativeSignInConfig`/`ParseNativeSignInConfig`, `BrowserAuthorizationURL`, `LoopbackRedirectURI`, `NewState`, `CanOpenBrowser`, `DefaultDeviceName`, `BrowserLoginFailedError`, the exchange and the secret scrubbing), `loopback.go` (the listener, `classifyRequest`, the `parse_qsl`-compatible decoding, the pages), `loopback_windows.go` (`SO_EXCLUSIVEADDRUSE`) and `loopback_other.go`; tests `browser_login_vectors_test.go` (all 98 vector cases, recorded) and `browser_login_test.go` (25 edge tests); `testdata/browser-login-vectors.json`, byte-identical to the reference (sha256 `9058adf2ad30fd8b7f255882ce718865170d0d4b84d36f8fbfa23bde51d1651e`).
- **Changed:** `control.go`: `LoginWithBrowser` delegates to the new unexported `loginWithDevice`, which takes an opener, and `openWith` opens with the caller's opener on its own goroutine or with `openBrowser` as before. `VERSION` and `version.go` to 0.15.0. `contracts/sdk-parity.json`: the candidate reference digest `49744ee385bf…` added beside `57c7e71f6456…`; the new `browser-login` capability with its implementation and test hashes; the `control.go` hash refreshed in `api-errors`, `chat-apps`, `connection-admission`, `connection-kinds`, `control` and `device-login`, after the full suite passed on the change, since none of their behaviour changed (device-login's reason says why the file moved). `contracts/conformance-results.json` regenerated by the suite: the `browser-login-vectors.json` block is new, and every other block is identical to the committed one. README ("Signing in through the browser"), CHANGELOG (0.15.0), QUICK_FACTS, FAQ, AGENTS.md (the sign-in rule), AUDIT and SUGGESTIONS.
- **Rationale for the listener:** the porting brief suggests `net/http`'s server for Go, but its behaviour rules decide otherwise. `net/http` answers a head it cannot read with its own text/plain 400 (and one over its limit with 431), without the page headers every answer must carry; it refuses an HTTP/1.1 request without `Host` before any handler runs, which the reference serves; and `Server.Close` does not wait for its connection goroutines. `loopback.go` therefore reads the request head itself, as the reference does over asyncio streams, counts every goroutine, and waits for them in `close`.
- **Rationale for the errors:** denied and expired are the device-login types, as the brief requires, wrapped so their messages say "browser sign-in" (`errors.As` and `errors.Is` reach them unchanged). A callback without a code needs "no status, but a code", which `*APIError` cannot express, hence `*BrowserLoginFailedError`.
- **Verification:** `test -z "$(gofmt -l .)"` passes; `go vet ./...` is clean, also with `GOOS=windows` and `GOOS=darwin`; `THALOVANT_CONFORMANCE_OUT=... go test -race -count=1 -timeout=5m -v ./...` passes: 426 top-level tests, 0 failures, 1 skipped (`TestNoiseInteropAgainstLiveHub`, needs a live hub), no data race. The 98 recorded `browser-login-vectors.json` case digests and the file digest equal the reference's `contracts/conformance-results.json`. `python3 check-sdk-parity.py --workspace <ws> --consumer thalovant-go-sdk` verifies the record against the reference's `main` (44b6e2b) and against the PR head (e3999cb). Two mutations were caught by the new tests (see AUDIT.md). `go run golang.org/x/vuln/cmd/govulncheck@v1.8.0 ./...` finds no reachable vulnerability and `go mod verify` passes. Not run here: the macOS and Windows test legs, which CI runs on the pull request.

Transparency Report. AI Model: Claude Opus 5.5 (claude-opus-5-5). Actions Taken: read the contract, the porting brief, the Python implementation, tests and vectors; wrote `browser_login.go`, `loopback.go`, the two platform files, the `control.go` delegation and both test files; vendored the vectors; regenerated the conformance record from the suite's own run; updated the parity record with hashes of the files the passing run tested; wrote the documentation and these records. Oversight: a lead agent coordinates the cross-SDK rollout and merges; the owner set the goal and the contract; hosted CI (the full OS matrix and the parity gate) runs on the pull request. Not merged, tagged or released by this change.

## 2026-11-08 — release 0.14.2

#88 (b4d5e55) was merged with `[skip ci]`, so no workflow ran on that push and no release was cut; v0.14.1 stayed the latest tag. `auto-release.yml` has no manual trigger and `release.yml` needs `VERSION` already bumped, so the release goes the way v0.14.1 did: this commit dates the CHANGELOG's Unreleased section as 0.14.2 (and adds the missing 0.14.1 entry), and on its push to `main` the Auto Release plan finds `home.go`, `intents.go` and `language_matching.go` changed since v0.14.1, bumps `VERSION` and `version.go` to 0.14.2 itself and publishes v0.14.2.

- **Changed:** `CHANGELOG.md` (0.14.2 and 0.14.1 headings), `QUICK_FACTS.md` (version), this file. No code.
- **Verification:** #88's CI passed on its head ed36579, whose tree is b4d5e55's (`e18417b9`); this PR's CI runs the full matrix on the same Go tree, and the release job runs `gofmt`, `go vet` and `go test` again on the bump commit.

Transparency Report. AI Model: Claude Opus 5.5 (claude-opus-5-5). Actions Taken: read the release workflows, wrote the CHANGELOG headings and these notes, merged once CI was green. Oversight: release authorised by the owner ("fix all the coderabbit issues", 2026-11-08); hosted CI gates the merge.

## 2026-11-08 — CodeRabbit review-body items on merged PRs

Every "Nitpick", "Outside diff range" and "Duplicate" item in CodeRabbit's review bodies on #23, #24, #29, #31, #48, #65, #69 and #70, checked against `main` at b160343. No inline thread on those PRs was still open.

| PR | Item | Disposition |
| --- | --- | --- |
| #23 | Reject an empty `etag` locally in `UpdateHub`/`DeleteHub` | Fixed since c2effa9 (#42): both refuse a blank etag with `ErrAPI` before any request (`TestEmptyHubETagFailsBeforeAnyRequest`) |
| #24 | Assert that `owner_id` is absent from the analytics query | Fixed since c2effa9 (#42), `TestControlPlaneGetsAnalyticsOverview` |
| #29 | The describe batch has no bound on requests in flight | Fixed before merge, in #29's own squash 2fe5972: `describeMany` sends at most `DescribeBatch` (32) at once |
| #31 | Remove the unused `protocolV3` | Fixed since c2effa9 (#42) |
| #48 | `session.go` and `inventory.go` missing from the auto-release paths | Fixed before merge, in 0215ebb: both listed, and every root `.go` file that is not a test counts |
| #48 | The scratch-symlink assertion could not fail | Fixed before merge, in 0215ebb: the symlink sits on the final cache path |
| #65 | `ListedIn` nil on the engine fallback | Fixed here, as the reference does it: empty (`[]`), not the asked languages, since nothing was listed by manifest; doc comment corrected |
| #65 | `Nearest: false` dropped by the option merge | Fixed since e2bb00f (#79, 0.12.7) |
| #65 | `en-x` read as `en` | Matches the Python reference (`_parse` stops at a singleton the same way), so not changed. Running both on 4,453 tags found two real differences, already listed in AUDIT.md, and both are fixed here: an empty subtag, and languages known through their macrolanguage |
| #69 | Keep the reply inside the 10 s bound | Fixed before merge, in #69's squash 60c6da3: one deadline from arrival, shared by the handler and the reply |
| #69 | A `Replier` that ignores its context leaves a goroutine per request | Fixed here: at most four replies still running past the bound, counted per subscription or, for calls on their own, per `Replier`; then none is started and the error says so; `Replier` doc states the contract |
| #69 | A handler that ignores its context leaves a goroutine per request | Fixed here: at most four handlers still running past their time; then a request is answered `timeout` without starting one, as the reference does with its four handler threads |
| #70 | HTTP: retire the session when an admitted write fails after its caller left | Fixed before merge, in #70's squash 5715299: `sendRetiring` with the channel-guarded `failSession` (`TestAWriteThatFailsAfterItsCallerLeftRetiresTheSession`) |
| #70 | MQTT: fail the generation in the same case | Fixed before merge, in 5715299: `failGeneration`, guarded by generation, same test |

- **Changed:** `home.go` (`homeOverrunLimit`, `homeBounds`, `replierOverruns`, `homeRun`; `AnswerHomeRequest` now calls `answerHomeRequest` with shared counts, replies kept apart per `Replier`, and `AnswerHomeRequests` passes its own), `intents.go` (`inventoryFromNames`, the `ListedIn` comment), `language_matching.go` (`UsualForm`). Tests: `home_link_test.go` (seven new tests, and the context-deaf Replier test now releases its goroutine so `-count=N` runs do not share it), `intents_test.go`, `usual_form_test.go`. CHANGELOG under Unreleased; parity reason and hashes in `contracts/sdk-parity.json`.
- **Verification:** `gofmt -l .` empty, `go vet ./...` clean, `go test -race -count=1 -timeout=5m ./...` passes (391 top-level tests pass, 1 is skipped: the live-hub interop test), and the new home tests pass 20 times in a row under `-race` and 3 times under `-shuffle=on`. Each new test fails with its fix taken out. The recorded conformance results are byte-for-byte what this change produces. The reference's parity checker (`check-sdk-parity.py --consumer thalovant-go-sdk`) verifies the acceptance and fails with the old evidence hashes.
- **Review on the fix PR (#88):** CodeRabbit asked for the shared reply count to be kept per `Replier` (`replierOverruns`, keyed by the `Replier` itself so only the same pointer or an equal value shares a count, an uncomparable value not counted, an entry dropped at zero) and for `TestASubscriptionCountsItsOwnStuckHandlers` to wait for other tests' slow handlers before reading the shared count; both done.
- **Release:** none cut here; the change touches `home.go`, `intents.go` and `language_matching.go`, so it is release-relevant for the next patch.

Transparency Report. AI Model: Claude Opus 5.5 (claude-opus-5-5). Actions Taken: read each review item and the current code, ran the Python reference's `usual_form` and this port's `UsualForm` on the same tags, wrote the fixes, tests and this entry. Oversight: hosted CI gates the merge; no human review before merge.

## 2026-11-06 — golang.org/x/net 0.62.0

Upgraded for CVE-2026-78661. Verification: `go build ./...` and `go test ./...` pass with Go 1.26.10.

Transparency Report. AI Model: Claude Opus 5.5. Actions Taken: ran `go get` and `go mod tidy`, then built and tested. Oversight: requested by the owner ("make sure all is perfect"); no human review before merge.

# Maintenance Report

## 2026-11-03 — CodeRabbit follow-up of #83

- `TestChatAppReadRoutesAskWhatTheAPIServes` (`chat_apps_test.go`) now asserts what `GetBridge` decodes (`Network`, `ETag`, `Bot.Username`), not only that it returned no error, as CodeRabbit's last review-body item on #83 asked. Test-only: no release. The `chat-apps` test evidence hash in `contracts/sdk-parity.json` is refreshed.
- Verification: `go vet ./...` and `go test -count=1 ./...` pass; the parity checker verifies the acceptance.
- Transparency: Claude Opus 5.5 (claude-opus-5-5) wrote the assertion and this entry; hosted CI gates the merge.

## 2026-11-03: chat apps (0.14.0)

- **Change:** added the owner routes under `/v1/bridges` to `ControlPlane` (`chat_apps.go`), typed
  models with string enums that keep unknown values, `SecretValue` for credentials, and
  `APIError.Fields` (`errors.go`, filled in `apiErrorFromResponse` in `control.go`). README section
  "Chat apps", CHANGELOG entry, version 0.14.0 in `VERSION` and `version.go`, and a `chat-apps`
  entry in `contracts/sdk-parity.json` with refreshed hashes for every capability whose evidence
  files changed (`control.go`, `errors.go`).
- **Review round:** `send` now returns an `*APIError` for a body cut short instead of the partial
  bytes, and `GetBridgeAvatar` reads at most 4 MiB (`sendWithin` in `control.go`).
- **Why:** hub owners can connect chat networks to their hubs, and every SDK exposes the same
  surface (the Python SDK is the parity reference).
- **Release:** the PR bumps the minor version itself, so the auto-release publishes v0.14.0 on merge
  instead of a patch bump.

### Verification

- `test -z "$(gofmt -l .)"`, `go vet ./...`: clean.
- `go test -race -count=1 ./...`: 384 top-level tests pass, 1 skipped (live hub only); 16 of them are
  new in `chat_apps_test.go`.
- README examples compiled in a scratch module against this tree.
- `check-sdk-parity.py --consumer thalovant-go-sdk`: verified; `chat-apps` reported as not yet
  known to the reference (expected until the Python reference declares it).

### Transparency Report

- **AI Model:** Claude Opus 5.5 (claude-opus-5-5).
- **Actions Taken:** wrote `chat_apps.go` and `chat_apps_test.go`, added `APIError.Fields`, bumped the
  version, and wrote the CHANGELOG, README and parity entries and these repository notes.
- **Oversight:** automated tests and CodeRabbit review; merged by the repository owner's delegated
  agent.

## 2026-11-03 — CodeRabbit follow-ups (#65, #66, #68, #73)

Four review threads were still unresolved on merged pull requests. Each was checked against `main` (f8ec1b3).

| Old PR | Finding | Outcome |
| --- | --- | --- |
| #65 | `ListIntents` forwards `en-US` unchanged and `UsualForm` suppresses the retry. | Already fixed in d61624f (#66, released in v0.10.4). `UsualForm` compares bytes (`language_matching.go`), so `Intents` retries `en-US` as `en-us`; `usual_form_test.go` pins it. `ListIntents` sends the tag as given, as the Python reference does. |
| #66 | Document `UsualForm`'s canonical spelling and byte comparison in the public artifacts. | The godoc already said the form is lower case because the manifest is keyed that way, and the parity contract acknowledged the reference digest. The CHANGELOG had no entry for v0.10.4. **Added here.** |
| #68 | `%#v` exposes `APIError.Problem`. | Already fixed in 5715299 (#70): `APIError.GoString()` (`errors.go`), tested in `api_error_vectors_test.go`. |
| #73 | The docs.thalovant.com Go page documented v0.9.3. | Already fixed on the docs site (#202 and the version syncs after it). The Go page installs with `go get` and points to Supported Versions, which lists v0.13.1. |

Verification: documentation-only change (CHANGELOG.md, this file, AUDIT.md). `CHANGELOG.md` is not a release path for `auto-release.yml`, so merging cuts no release. `go test ./...` was run on `main` while probing `UsualForm`.

## Transparency Report

- **AI Model**: Claude Opus 5.5.
- **Actions Taken**: Verified four CodeRabbit threads against current code, the Python reference and docs.thalovant.com; added the missing v0.10.4 CHANGELOG entry; probed `UsualForm` on edge tags against the reference (see AUDIT.md); wrote this report and AUDIT.md.
- **Oversight**: Pull-request CI. No human reviewed this change before the pull request was opened.

**Managed hub recovery.** Keep the deadline and correlation cases in reply_deadline_test.go alongside the shared vectors.
