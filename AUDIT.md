## 2027-01-02 - Fixed: HTTPS polling followed a redirect on a client assigned after `Connect`

Run on a pod of the test cluster (Go 1.26.9): the new tests pass; the 138 cases of the first version fail on `main` at `7cce07a`, and the 46 cases with an address that cannot be parsed fail on the first version of this change.

Found, on `main` at `7cce07a`:

- **A client swapped in after `Connect` brought redirects back.** `request` (`transport.go:775`) called `t.HTTPClient.Do(req)` on whatever the exported field held, and the request's URL carries the access key (`transport.go:767`). `connectAttempt` (`transport.go:237-253`) replaces the field with a copy that follows no redirect, once; a later assignment was not copied. On a 307 or 308 the client sent the same request, body included, to the address the answer named.

Fixed:

- `request` sends through `withoutRedirects` (`transport.go:781`, `transport.go:828`): a copy of the client, made for each request, that returns the 3xx. The answer is `ErrConnection` "HTTP <path> status <code>"; it names neither the key nor the new address. The caller's client is not changed. `http_redirect_test.go`.
- **Review finding (CodeRabbit, pull request 126): a `Location` that cannot be parsed went into the error.** `net/http` parses `Location` before it asks `CheckRedirect`, and returns `failed to parse Location header "<value>"` for one it cannot parse. `scrubTransportError` cleans only the request's own URL, so `ErrConnection`, and with it `LastError`, held the whole value: the new address, and the access key when the answer repeated the request's query. Older than this change, on `connectAttempt`'s copy too. The copy now sends through `noLocation` (`transport.go`), which takes `Location` off a 3xx answer before `net/http` reads it: the answer is returned as it is and the error is the status, as for any other redirect. `ControlPlane` was not affected: it keeps nothing of a transport error (`control.go`, `apiUnreachableError`).

Still open:

- **A `RoundTripper` that follows a redirect by itself** is the caller's code, below anything `http.Client` decides: the SDK cannot see it. None of the standard library's does.
- **`HTTPTransport.HTTPClient` is read without a lock.** Assigning it while a request runs is a data race, as before.
- **A client assigned after `Connect` with no cookie jar** loses the hub's replica-affinity cookie that `connectAttempt` arranges a jar for. Older than this change, not touched.
- **Not run:** `-race`, Windows, macOS, a real hub.

## 2027-01-01 - Fixed: the access key went out unencrypted on `ws://`; `ListClients` was missing

Nothing in this entry was compiled or run: this change was written on a machine that may not build. `gofmt -l` and the parity checker are the only tools that read it. The tests named below have never run.

Found, on `main` at `c991fed`:

- **The access key on a cleartext link.** `authorizedWSSURL` (`transport_wss.go:1009-1020`) took `ws://` for any host and put the access key in the URL query (line 1018); `connectGeneration` dialed it (line 195). Anyone on the path could read the key. HTTPS polling (`requireTLSEndpoint`, `transport.go:115`) and MQTT (`transport_mqtt.go:102`) already refused a link without TLS; the WebSocket link was the one that did not.
- **No `ListClients`.** The Python SDK has `list_clients` (`src/thalovant/control.py`, both clients). Here `connections.go` had `GetClient` and `DeleteClient` only.

Fixed:

- `authorizedWSSURL` (`transport_wss.go:1025`) refuses `ws://` unless the host is `localhost`, in `127.0.0.0/8` or `::1` (`isLoopbackHost`, line 1050), before the key is added and before any dial. The error is `ErrCleartextRefused` (`errors.go`), a kind of `ErrConnection`, and names the host only. `WSSTransport.AllowCleartext` (line 36) and `ClientOptions.AllowCleartext` (`client.go:259`) opt in. Tests: `wss_cleartext_test.go`.
- The refusal is not retried. `HubSession.Run` returns it at once (`runWatching`, `session.go:591`), before the supervisor is asked, so the shared rules (`testdata/link-keeping-vectors.json`) are untouched. A question does not wait for the link on it (`questionWorthWaitingFor`, `question.go`). `Healthcheck().LastError` names it. The first version of this change dialed it again without end.
- `::ffff:127.0.0.1` is refused. The first version took it, because `net.ParseIP` reads it as `127.0.0.1`; the other SDKs refuse it.
- `ControlPlane.ListClients` and `ClientListOptions` (`connections.go:207-242`), with the request of the Python SDK. Tests: `list_clients_test.go`.

Still open:

- **`HubSession.Run` still retries the two other TLS refusals.** HTTPS polling (`requireTLSEndpoint`, `transport.go:121`) and MQTT (`transport_mqtt.go:102`) refuse a link without TLS with a plain `ErrConnection`, which `linkOutcome` (`session.go`) reads as a failed link. Nothing is sent. See `SUGGESTIONS.md`.
- **`Warm` and `Probe` do not report the refusal.** A program that calls `Probe` itself instead of `Run` gets no error from a failed dial, this one included. `Connect`, `Ask` and `Emit` return it.
- **No typed page for `ListClients`.** It returns `map[string]any`. The Python SDK returns the raw body too and names none of its fields, so a struct would be a guess. The test body uses made-up field names on purpose.
- **A limit of zero.** `Limit` 0 or less sends 100, as `ListHubs` does. The Python SDK sends whatever it is given.
- **A bad endpoint is quoted whole.** When the endpoint does not parse, `authorizedWSSURL` returns the parser's error (`transport_wss.go:1028`), which quotes the endpoint, a password written in it included. It ends up in `Healthcheck().LastError`. The access key is not in it. Older than this change, not touched.
- **`localhost` is trusted by name.** A machine whose `localhost` points elsewhere sends the key there. Other names are never resolved.
- **The Python SDK's rule is not merged yet** (`allow_cleartext`). The loopback rule was read against the unpublished Python and .NET code and is the same. The parity record holds no digest for it.
- **The documentation site** (`docs.thalovant.com`, Go SDK page) does not mention either change yet.

## 2026-12-26 - Fixed: a hub that is gone without a word kept its link

A hub that lost its power, or a router that forgot the connection, was found out when a question went unanswered or when TCP gave up after minutes. The WebSocket link now pings after 20 seconds of silence and ends when nothing comes back within 10 (`keepAsking`, `ping.go`; `connectGeneration`, `transport_wss.go`; `ping_test.go`). Known limits:

- **A long upload on a slow line.** The hub's answer cannot come before the hub has read what was written ahead of the ping. If that takes more than 10 seconds and the hub says nothing meanwhile, a sound link is dropped. The Python SDK has the same limit. Read, not measured.
- Only the WebSocket link pings. MQTT has its own keep-alive, and HTTPS polling asks the hub all the time.
- A program that takes no events for a while holds the reader. The 10 seconds count only while the reader listens, so a dead link is found out after the program takes events again.
- Tried on loopback hubs with shortened times, not on a hub that lost its power.

## 2026-12-26 - Fixed: a reply waited for the question that needed it; a session follows a sleep and a new network

`HubSession.Reply()` (`session.go`) took the session's gate, which an `Ask` holds until its answer. A hub that asks something during a question and needs that reply to answer got it after the question had timed out. It now goes out on the present link beside the question. Tests: `TestAReplyGoesOutWhileAQuestionWaits`, `TestAReplyThatFailsLeavesTheLinkToTheQuestion`, `TestAReplyOvertakesAQuestionAndNothingElse`.

`HubSession.Run()` replaces its link when the computer moved (`moves.go`, `leaveBehind` in `session.go`, `moves_test.go`). Known limits:

- A session nobody runs is not watched, and a sleep of less than 20 seconds on the same network is not seen. A link that such a sleep broke is found out by the ping since 0.17.19 (see above).
- A temporary IPv6 address that is renewed, or a VPN that starts, replaces a link that may still have worked. So does a clock put forward by more than 20 seconds. It costs one reconnection, never a question.
- HTTPS polling and MQTT say goodbye to the hub when they close, for up to 2 seconds on a dead network. It holds up no dial. A real change of network was not tried with either of them.
- `Run` returns once the close of an old link has returned. A client of your own whose `Close` ignores its context holds it.
- A `Reply` beside a question is not counted as a call: a link that is replaced just as the question ends can cut it, and it then returns an error (`TestAReplyWhoseLinkAMoveClosedIsAnError`).
- **MQTT status.** The broker publishes the old connection's will, a retained "offline", when it finds that connection dead: up to 90 seconds later (`SetKeepAlive`, `SetWill`, `transport_mqtt.go`). That can replace the new link's "online" while the new link is up. Read, not tried on a broker. The old client itself never connects again (`SetAutoReconnect(false)`). A client id that stays the same would let the broker end the old connection first.
- **HTTPS polling.** The hub knows the old and the new link by the same access key. When the old `/disconnect` takes more than 250 ms, the new link is asked for before the old one is given back: the hub can refuse it until then, and a late `/disconnect` could end the new one. Read, not tried on a hub.

Fixed after the automated review, each with a test that fails without it:

- A sleep during a dial was forgotten when the dial ended. `Run` now looks every 2 seconds whatever it waits for (`keepLooking`, `moves.go`), so a dial of more than 20 seconds is not taken for a sleep.
- `Reply` went past any call, a `Connect` and an `Emit` included. It now passes a question only.
- A `Reply` that could not be encoded cut the question's link, because the client cleans up after a failed send (`Client.emitOwned`, `client.go`).
- A `Reply` still waiting for the hub's word returned `nil` when a move closed its link. The session's own close counted as the caller's (`Client.closeLink`).
- `Close` could hold the session while it waited for an old client whose close only `Run` ends, and `Run` waited for the session. Calls in line now end when the session closes (`acquire`).
- `Run` returned `ErrConnection` when the session closed while it waited to drop a dead link. It returns `nil`, as at any other close (`runWatching`).
- A `Reply` in line behind another one did not end when the session closed (`replyBeside`).
- A sleep that fell inside a look, between its two readings of the clock, was lost (`moves.next`).

## 2026-12-25 - Fixed: a question's time was counted in pieces, and running out of it took the link down

Evidence: `question_deadline_test.go` on 0.17.16 (commit `5db0907`): all 8 tests fail.

- `HubSession.Ask()` (`session.go`) bounded neither the wait for the session nor the first dial by `Timeout`, and treated its own "too late, not sent" as a broken connection. Now `callWith` has a limit, and an error that carries `errNothingSent` on a live client keeps the client.
- `Client.askWithBudget()` (`client.go`) opened a second recovery window after the session's. `ensureForQuestion` now hands its `questionWait` over.
- The end of the window was looked at before the wait for `connectionGate` and the transports' send locks, not after. `questionSend` (`question.go`) is asked just before the first byte (`Client.emit`, `WSSTransport.writeGeneration`, `noiseChannel.sendRetiring`), and withdraws a question that is still queued.
- `linkProven` was one flag. `linkProof` numbers the connections, so an older wait cannot erase a newer one, and `Client.Close()` clears it again once a running `Connect` is done.
- `MqttBrokerCredentials.String()` and `Map(false)` (`identity.go`) printed the broker URL as written, `user:password@` included, and `Identity.Summary()` copied the metadata as it was. Both now follow the Python SDK. Test: `TestIdentitySummaryIsSafeInALoggedContainer`.
- `redactURLUserinfo` (`redaction.go`) cut a line break directly after the `@` along with the credentials, cut the path of `mqtt:/alice@example.com` as if it were a login, missed a URL behind a control character, and showed a password that holds a backslash. `IdentityFromMap` (`identity.go`) let a blank `default_port` hide a filled `port`. Both now follow thalovant-python-sdk #135 (`docs/question-deadlines-porting.md`), and `SelectedHubEndpoint` prints without `user:password@`. Tests: `redactionCases` and `TestABlankPortHidesNoOther` in `parity_0_14_2_test.go`.

Still open:

- **A secret-bearing value inside a logged map, slice or struct** keeps its secrets in `slog.JSONHandler`: `encoding/json` asks `MarshalJSON`, not `LogValue`, and `json.Marshal(identity)` is how an identity file is saved, so it cannot redact. `fmt` prints the secrets of a value held in an unexported field of the caller's struct, where it may not call methods. `FAQ.md` says what to log instead.
- **Closing a failed link is not inside the timeout.** After a question that did reach the wire fails, the session closes the client before `Ask` returns. That is immediate, except while a frame is stuck in the socket: then it takes up to the client's `ConnectTimeout`.
- **A `connect` function that ignores its context** holds `Ask` until it returns. The link it makes is kept for the next call.
- **A transport of your own** cannot say that a question is still queued inside it, so once it has the question the SDK assumes the hub may have it.
- **A `connect` function that returns a client which is not connected yet.** The client makes the link itself, and when that fails the question ends at once. A Python session asks again inside the 6 seconds.
- **A printed `BootstrapIdentityResult` still shows the client answer**, its secrets replaced. The Python SDK leaves the client out of its printed form.

## 2026-12-24 - Fixed: a send, and the health check, reported success on a link the hub refused

Found in the Python SDK (thalovant-python-sdk #134) and present here. After an XX handshake the client's key travels in the last handshake message; the hub accepts it by saying nothing and refuses it by closing. `Client.Emit()` (`client.go`) went to `WSSTransport.sendHiveMessage()` (`transport_wss.go`) and returned `nil` once the frame was written, so a send made before the hub's close arrived was reported sent and lost. `Client.Healthcheck()` returned the transport's flags, which said connected. The refusal was only read by `Connect`.

Evidence: `sent_means_accepted_test.go` run against 0.17.15 (commit `20bdb64`): 37 to 39 of 45 cases fail (two depend on timing there), 26 of them with "reported as sent on a link the hub refused" (13 public sends, each with close 1008 and with no status). All pass with the fix.

Fixed in `hub_link.go` (`hubLink`, `settleConn`, `Client.publish`, `Client.confirmSent`, `Client.HealthcheckContext`), `transport_wss.go` (`openSettleWindowLocked`, `recordReadFailure`, `endedLocked`, `writeGeneration`), `client.go` (`Emit`, `Healthcheck`) and `hive.go` (`sendHive`).

Still open:

- **`Ask` and `Query` on a refused link end at their own timeout**, with `ErrTimeout`, not with the refusal at once. They never reported success. See SUGGESTIONS.md.
- **`HubSession.Connect` keeps its own settle timer** (`HubSession.settle` in `session.go`): it looks at the link every 25 ms from another goroutine. If the goroutine reading the socket has not run by the end of the window, it can still count a link whose close is unread. A send on that link is then caught by the per-connection verdict.
- **A refusal later than 750 ms after the handshake is not seen** by a send. That is the link-keeping contract's window.
- **The window ends about 25 ms late** (`settleConfirm`): the reader looks at the socket once more before it calls the link quiet. A close read in those 25 ms is still read as a refusal.
- **A connection that silently ignores read deadlines** (a custom `websocket.DefaultDialer.NetDialContext` returning such a connection) never ends the window; a first send on it fails with `ErrTimeout` after 5 s (`hubSettleLimit`). One that returns an error from `SetReadDeadline` falls back to a timer.
- **MQTT and a caller's own transport** have no close to read, and HTTP polling relies on the hub answering each request. No wait was added there.
- **A write that fails** on a link the hub has not spoken on now takes up to 250 ms longer to return (`closeCodeGrace`), so the reader can deliver the hub's close first.

## 2026-12-17 - Fixed: a question was lost to a short disconnect; open: one written to a dying link

A question asked while the link was down, or whose link died before its first byte, failed at once (`Client.AskWithOptions()` (`client.go`, `question.go`); `question_over_a_dropped_link_test.go`). Fixed by a bounded wait. Still open by design: a question written to a connection that is already dead but not yet known to be, or cut mid-answer, fails and is not resent, because nothing says whether the hub ran it.

## 2026-12-15: known trade-off, slashless special-scheme text loses what precedes `@`

Redaction runs on every string a hub or client map holds, so plain text that starts like a slashless special-scheme URL, such as `https:meet me @ 5pm` or `file:notes@2026.txt`, is shortened (`https: 5pm`, `file:2026.txt`). A URL reader treats those values as userinfo plus host, so they are cut on purpose: leaking a password costs more than a mangled note. Raised by CodeRabbit on the Go and Rust pull requests; not changed.

## 2026-12-14 — Fixed in 0.17.10: a password left in `mqtt://user:pw\@host`, and a rewritten path

`urlAuthority` (`redaction.go`) stopped every authority at a backslash, so for a non-special scheme the userinfo `user:pw\` was not seen and the password stayed; its tab/newline retry returned the squeezed copy, which removed a newline from the path. `userinfoSpan` is scheme-aware and the cut is made in the original text (`redactionCases`, `parity_0_14_2_test.go`).


## 2026-12-15: fixed, userinfo kept in `https:user:pw@host`

Found by CodeRabbit in the previous pull request. The URL prefix required a slash or backslash after the scheme, so for a special scheme (`http`, `https`, `ws`, `wss`, `ftp`, `file`) `https:user:pw@host` kept its password in the redacted output and the identity's printed form. `urlPrefix`/`userinfoSpan` in `redaction.go` now accepts no slash after a special scheme (case-insensitive) and still requires one for any other scheme, so `mqtt:zoé@example.com` is untouched. Tests: parity_0_14_2_test.go. Same fix as the Python reference thalovant-python-sdk #128.

## 2026-12-14 — Fixed in 0.17.7 (CodeRabbit, PR 106): an `APIError` value under `%#v`/`%d`, and an object `detail`'s own `input`/`ctx`

Evidence: the first 0.17.7 `Format` had a pointer receiver, which is not in a value's method set, so `fmt.Sprintf("%#v", *apiErr)`, `%d` of a value, and either verb on a struct holding an `APIError` value walked the fields and printed `Problem`. `withoutEchoedInputs` (`errors.go`) cleaned the lists inside an object `detail` but kept that object's own `input` and `ctx`, so `{"detail":{"type":"value_error","input":…}}` reached `json.Marshal`. Fixed: `Format` has a value receiver (a nil `*APIError` prints `<nil>`, fmt's own answer), and an object `detail`'s `input`/`ctx` are `[omitted]`. Tests: `api_error_privacy_test.go` (`value %#v`, `value %d`, `field %#v`, `field %d`; `TestWithoutEchoedInputsOmitsAnObjectDetailsOwnInput`; nil under four verbs).

## 2026-12-14 — Parity with Python 0.14.2 (0.17.9): what was missing, what was there

Evidence: the checks below come from reading the code against `docs/0.14.2-porting.md` and from the suite run after the change (`go test -count=1 -p 4 ./...`, results in `MAINTENANCE_REPORT.md`). `TestProblemFieldNamesFollowTheCodeRules` (`chat_apps_test.go`) failed after the `fields` change, since it pinned the old rule that a list with no strings is no list, and was updated with it.

- Missing and fixed: `detail` from `message` (`problemFields`), `fields` with an empty list winning (`problemFieldNames`), `input`/`ctx` dropped from intercom error bodies (`apiErrorForRoute`, `control.go`; `MarshalJSON` and `Format` of #106 only hid them when printing, `Problem` held them), a default port written out in a native sign-in callback (`sameTarget`, `native_auth.go`: the port was compared through `url.URL.Host`, but `https://host:443` and `https://host` were two addresses), and the redaction of `user:password@` (`redactURLUserinfo`, `redaction.go`: a value that did not parse, a scheme-less `//user:pw@host` and `identity.default_master` kept their password; `redactEndpointCredentials` rebuilt the URL through `url.URL.String`).
- Already there: an unreachable API keeps no transport cause (`apiUnreachableError`, `errors.go`; `control_transport_error_test.go` and now `TestAnUnreachableAPIKeepsNoTransportError`). #106's value-receiver `APIError.Format` and `MarshalJSON` (which write a detail object's own `input`/`ctx` as `[omitted]`) are compatible with item 3: they cover the non-intercom routes, where the shared vectors want `Problem` whole; on intercom routes nothing is left to omit.
- Fixed in the same PR: `Identity.String` (`identity.go`) printed `DefaultMaster` with its userinfo, so `%v`, `%+v`, `%#v` (`GoString`), `Format` and `LogValue`, which all reuse `String`, wrote a password into any log line that printed an identity. It now uses `redactURLUserinfo`, as `Summary(false)` does (`TestAnIdentityPrintsNoUserinfoOfItsHubURL`). `json.Marshal(Identity)` is the identity-file form and keeps the value as stored.
- Lenient spellings (CodeRabbit on the Node port): `net/url.Parse` reads userinfo only after `scheme://` or `//`, with the scheme in any case (covered: `HTTPS://user:pw@host`). `https:/user:pw@host` (one slash), the backslash forms and a tab in the scheme give a path, an opaque part or an error and no user, so no userinfo is read from them and they are kept as written, as the reference does; `TestURLSpellingsWithUserinfoAreCutAndTheOthersAreNotURLsWithUserinfo` fails if a future Go release starts reading one.
- Known limit: a sentence the API writes into `detail` or `message` on an intercom route is kept as sent; only the members `input` and `ctx` are removed, as in the reference.

## 2026-12-14 — Fixed in 0.17.7: `%d`, `%x`, `json.Marshal` and nested `slog` of an `*APIError` printed a 422's echoed words

Evidence: a probe on `5f434dd` printed `Problem` (`map[errors:[map[input:…]]]`) under `fmt.Sprintf("%d", err)`, under `%+v` of an `APIError` value, and through `json.Marshal(err)`. `log/slog`'s JSON handler did the same for an error nested in a struct (`errors.go` `APIError`: only `Error()` and `GoString` were defined, so non-string verbs and `encoding/json` walked the fields). The API echoes the request in `errors[].input`/`ctx` on every route outside its no-echo list (`thalovant-api` `app/middleware/errors.py` `NO_ECHO_PREFIXES`). Fixed by `(*APIError).Format`, `APIError.String` and `APIError.MarshalJSON` (`withoutEchoedInputs`, `[omitted]`). Tests: `api_error_privacy_test.go` (16 printed forms, `Problem` unchanged, nil and empty cases). Still open, by contract: `Problem` itself keeps `input` and `ctx`, because the shared `api-error-vectors.json` require it (`SUGGESTIONS.md`). The review L5 entry below is narrowed to that.

## 2026-12-14 — Parity audit: on par with the Python reference; `GetProfile` was the one missing route

`check-sdk-parity.py --workspace … --consumer thalovant-go-sdk` (Python `origin/main` `2d5a1bc`, digest `e1c20e173380`) verified every capability with nothing planned. The route comparison found `GET /v1/users/profile` (`get_profile`) missing. It is now `GetProfile` (`control.go`), tested in `api_error_privacy_test.go`. Not in any SDK, the reference included: `/v1/notifications`, `/v1/fleet/*`, board logs, firmware, device control, and `ai_disclosure` on token answers (`SmartGic/audit/SDK_PARITY_2026-12-14.md`).

## 2026-11-15 — Fixed in 0.17.2: secrets printed by `fmt`, `slog` and `json` of a create result

Evidence: `go test` before the fix failed `TestSecretBearingTypesRedactUnderEveryVerb` for `BootstrapIdentityResult` (`%v` through `Client["initial_identify"]`, `control.go` `CreateClientIdentity`), `Identity` and `MqttBrokerCredentials` (`%#v`, `%d`, slog JSON; `identity.go`), `ControlPlane` (`%#v`), `NativeSignIn` and `ClientContextOptions`. All are now redacted by `redaction.go`. Still by design: `json.Marshal(Identity)` and `json.Marshal(MqttBrokerCredentials)` carry the real values (identity file and wire form); the exported fields and `Summary(true)` reveal on request; `Client`/`Hub` are plain maps, so `fmt.Println(result.Client)` prints what the API sent (`initial_identify`): print the result, not its raw map.

## 2026-11-11 — Intercom (0.16.0): `AnnounceOptions` printed the text (security review L4), now redacted

`AnnounceOptions` (`intercom.go`) is a plain struct, so `%v`, `%+v`, `%#v`, `%d` or a `log/slog` handler printed `Text`. It now implements `String`, `GoString`, `Format` and `slog.LogValuer`, which print `<N chars>` (`intercom_test.go`, `TestIntercomAnnounceOptionsNeverPrintTheText`). Still open: `json.Marshal(options)` prints the field, because a `MarshalJSON` that hid it would make a caller who stores the options lose the text silently; nothing in the SDK marshals the struct (`announceBody` builds a map).

## 2026-11-11 — Intercom (0.16.0): `APIError.Problem` keeps the whole API body (review L5)

Fixed in 0.17.9 for the intercom routes: `apiErrorForRoute` (`control.go`) removes `input` and `ctx` at any depth before `Problem` is made, so a caller who logs `Problem` itself no longer writes what the API echoed under those names (corrected 2026-12-25: a person's words in any other member, such as `message`, stay). Every other route keeps the whole body on purpose (the shared vectors require it): `Problem` of a non-intercom 422 can still hold the request as sent, and `fmt`, `slog` and `json.Marshal` of the error omit it (0.17.7).

Test run behind these entries: `go test -count=1 ./...` (Go 1.26, linux/amd64, 2026-11-11): 504 top-level tests, 503 passed, 0 failed, 1 skipped (`TestNoiseInteropAgainstLiveHub`); `gofmt` and `go vet` (linux, windows, darwin) clean.

## 2026-11-11 — Intercom (0.16.0), final API: this SDK does not NFC-normalise the text

`AnnouncementText` (`intercom.go`) trims, counts runes and refuses `<`, `>`, controls, bidirectional and other format characters, invalid UTF-8, private use and line/paragraph separators, as the API does; but the API (and the Python and Node SDKs) NFC-normalise first and count after. The Go standard library has no normaliser and `golang.org/x/text` is not a dependency (`go.mod`), so a decomposed text (`e` + U+0301 per letter) counts double here and can be refused locally that the API would accept once composed. The reverse, a text that NFC lengthens, is refused by the API (422), never sent short. Pinned by `TestIntercomTheTextIsTrimmedAndCountedAsSentWithoutNormalisation`. Documented in `README.md` and `FAQ.md`.

## 2026-11-11 — Intercom (0.16.0), final API: the timezone and Unicode checks use this build's databases

`validIntercomTimezone` (`intercom.go`) asks `time.LoadLocation`, so a name is valid when this machine's tz database (or `time/tzdata`, if the program imports it) knows it; the API asks its own, case-sensitively on Linux. Where no database exists (a minimal container without `/usr/share/zoneinfo`, Windows without a Go install) every name looks unknown, so a probe with `America/New_York` finds that out and only the shape is checked; the API decides (`TestIntercomTheZoneShapeIsTheFallbackOnlyWhereThereIsNoTimezoneDatabase`). `unicode.In` uses the Unicode version of the Go release (`go.mod` says go 1.26.9): a character assigned later than the API's Unicode can pass here and be refused there, or the reverse. The API's answer stays authoritative; the 422 is the fallback.

## 2026-11-11 — Intercom (0.16.0), final API: `ListIntercomSpeakers` returns an `IntercomSpeakerList`

It returned `[]IntercomSpeaker`. The list now carries `PolicySynced` and `UnavailableReason` beside the items, as `AnnouncementList` does, so the return type changed (the branch is unreleased; nothing on `main` calls it). `IntercomSpeaker.PolicySynced` is a `*bool` (nil on list items, set on the PATCH answer) and `IntercomDelivery.Detail` is a plain string where the other SDKs have null (`""` is "none").

## 2026-11-11 — Intercom (0.16.0), final API: fixed in this round

- **Rooms, groups and the key length** (was L6): `intercomTargetsBody` caps every list at 50 names of 64 characters and `validIdempotencyKey` caps the key at 128 printable ASCII characters (`TestIntercomATargetListHoldsAtMost50NamesOfAtMost64Characters`, `TestIntercomAnIdempotencyKeyIsAtMost128PrintableASCIICharacters`).
- **A replayed announcement is marked** (`Announcement.Replayed`, from `Idempotency-Replayed: true`, kept after `Wait`; `TestIntercomAReplayedAnnouncementSaysSoAndAFirstAnswerDoesNot`, `TestIntercomAReplayedSendingAnnouncementStaysReplayedAfterWait`).
- **The text rule is the API's** (was: 1-280 and control characters only; `TestIntercomATextTheAPIWouldRefuseIsRefusedFirstAndNeverEchoed`).
- **Quiet hours** that are on need a real IANA zone and `Start != End` (`TestIntercomAnUnusableDoNotDisturbIsRefusedBeforeAnythingIsSent`).
- **`hub_unreachable` and `not_cancellable` decide by code**, whatever the status, as in the reference (`TestIntercomTheCodesDecideWhateverTheStatus`); the 13 new codes have typed refusals (`TestIntercomEachNewProblemCodeIsItsOwnTypedRefusal`).

## 2026-11-12 — Intercom (0.16.0): fixed in review round 2 (CodeRabbit PR 92)

- **A 403 with `urgent_scope_required` and the generic "Insufficient scopes" sentence was only an `ErrAuth`** (`errors.go`, `APIError.refusal`): the intercom code now wins (`intercom_test.go`, `TestIntercomTheUrgentScopeCodeBeatsTheGenericInsufficientScopesRefusal`).
- **A POST answer with an `id` but no `status` dropped the announcement** (`intercom.go`, `Announce`): the partly decoded announcement now comes back with the error (`TestIntercomAnAnswerWithAnIDButNoStatusKeepsTheID`).
- **Docs said `Wait` needs `intercom:read` as well, and that cancel is owner/admin only**: both were wrong against the API (`thalovant-api` `app/auth/utils.py:232`, `app/routes/intercom.py` `cancel_announcement`); corrected.

## 2026-11-11 — Intercom (0.16.0): a poll that fails after the POST

`ControlPlane.Announce` with `Wait` (`intercom.go`) sends the POST, then polls `GetAnnouncement` (`intercom:read`, which `intercom:send` implies: `thalovant-api` `app/auth/utils.py` `expand_granted_scopes`). A 429 or a network error fails a poll after the announcement was accepted. `Announce` now returns the last accepted `Announcement` with the error, so its ID is not lost (`intercom_test.go`, `TestIntercomAFailedPollKeepsTheAcceptedAnnouncement`); a retry still needs the same `IdempotencyKey` to avoid speaking it again.

## 2026-11-11 — Intercom (0.16.0): the text is in the request body

`announceBody` (`intercom.go`) builds the body that holds the text and `ControlPlane.Announce` sends it; nothing logs or returns it, and `Announcement` never carries it (`intercom_test.go`, `TestIntercomAnnounceSendsTheContractBody`). It is not redacted from an `*APIError` the API echoes it in (`APIError.Problem` keeps the body, `Error()` never prints it); the contract says the API never echoes it. The announcement listing shape (`items`, `next_cursor`) is taken from the contract; `data` and `cursor` are read too. Not exercised against a live API.

## 2026-11-06 — CVE-2026-78661 in golang.org/x/net

HIGH, found by the dependency scan in infra-manifests' `contracts` gate at v0.61.0, fixed in v0.62.0. `go.mod` now requires v0.62.0. The scan reads this repository's `go.mod`, and it blocks every infra-manifests pull request until the version moves.

# Audit

Known issues, technical debt and their status, from test runs and code reading. Each entry names the code it concerns.

Evidence: `go test -race -count=1 -timeout=5m ./...` on 2026-11-08 (Go 1.26.10, linux/amd64): 448
top-level tests pass, 0 fail, 1 skipped (`TestNoiseInteropAgainstLiveHub`, which needs a live hub).
`gofmt -l .` is empty and `go vet ./...` is clean for linux, windows and darwin. The parity check
(`check-sdk-parity.py --consumer thalovant-go-sdk`) verifies the acceptance record against the
Python reference's main (44b6e2b, digest `57c7e71f6456`) and its final browser sign-in PR head
(39e31d8, digest `6dfb3bb31ac7`), and every recorded `browser-login-vectors.json` case digest (119)
equals the reference's.

## Verified in this change (browser sign-in, 0.15.0)

- All 119 cases of `testdata/browser-login-vectors.json` (byte-identical to the reference at
  39e31d8, sha256 `b0c73f808c4f…`) run in `browser_login_vectors_test.go`; the 98 cases of the
  first round record exactly the digests they did. The 27 callback cases run a second
  time through a real listener (`TestBrowserLoginCallbackVectorsOverTheListener`). `sign_ins` and
  `chooser` run for real: a loopback httptest API checks every request, a raw TCP client plays the
  browser, and the exchange's verifier is checked against the URL's challenge before it is recorded.
- No secret reaches an error: the vectors check every printed form of every error against the
  synthetic secrets, the generated verifier and the state (`assertBrowserNoSecrets`); a 422 that
  echoes the code and the verifier, in values and in a key, is redacted in every field
  (`TestAnEchoedCodeAndVerifierNeverReachTheError`; `withoutSecrets` and `redactAll` in
  `browser_login.go`).
- No goroutine outlives a sign-in: the listener counts its accept loop and every connection
  (`loopbackListener.goroutines` in `loopback.go`) and `close` waits for them; checked by stack on
  every path, a panicking `Prompt` included (`TestNoGoroutineOutlivesTheSignInOnAnyPath`), and an
  idle connection does not hold the sign-in (`TestAConnectionThatSendsNothingDoesNotHoldTheSignIn`).
  Two mutations were run and caught: calling the `Opener` synchronously
  (`TestBrowserLoginPrintsTheURLAndDoesNotWaitForTheOpener` fails), and not closing the port on
  acceptance (`TestASecondAnswerAfterTheFirstIsTurnedAway` fails).
- Callback values decode as CPython's `parse_qsl` decodes them, checked against its output for 12
  queries (`TestCallbackValuesAreDecodedAsPythonsParseQslDecodesThem`; `formPairs`, `formUnquote`,
  `utf8Replacing` in `loopback.go`).
- Device login is unchanged: `LoginWithBrowser` delegates to `loginWithDevice` (`control.go`), and
  `device-login-vectors.json` and the existing `TestControlPlaneLoginWithBrowser*` tests pass
  unchanged; every other recorded vector result is identical to the committed record.

## Fixed from the review of #90 (CodeRabbit, 2026-11-08)

Each with a test that fails without the fix (checked by reverting the fix and re-running it):

- **The exchange could be replayed by the HTTP transport.** HTTP/2 replays a written body on a
  stream the server reset with `PROTOCOL_ERROR` (golang/go#47635), and a code presented twice
  revokes the first token. The exchange now goes through `sendNoReplay` (`control.go`), with no
  `GetBody` (`TestTheExchangeIsNeverReplayedByTheTransport`).
- **A refused exchange could keep a token, or half an escaped secret.** `redactExchangeAnswer`
  (`browser_login.go`) decodes the body, redacts the code, the verifier, the state and every
  `access_token`/`refresh_token`/`id_token` value, and only then is the display line built and cut
  (`TestARefusedExchangeKeepsNoTokenAndNoHalfSecret`).
- **A consent-page `error` carrying the state was repeated in `BrowserLoginFailedError.Code`**
  (`browserLogin`; `TestAnErrorThatCarriesTheStateIsNotRepeated`). The Python reference repeats it
  too (`_browser_login` in `control.py`).
- **A `Prompt` that cancelled the sign-in still opened the browser** (`presentBrowserLogin`;
  `TestAPromptThatCancelsTheSignInOpensNothing`).
- **Unbounded connections.** The listener handles at most `loopbackMaxConnections` (64) at once
  (`loopback.go`, `serve`; `TestTheListenerHandlesABoundedNumberOfConnections`).
- **Configurations no request can use were usable:** an authorization endpoint on port 0, a token
  endpoint with a malformed escape (`/v1/%zz`), and a `[]string` method list was refused
  (`validPort`, `usableTokenEndpoint`, `ParseNativeSignInConfig`; `TestEndpointsNoRequestCanUseAreUnusable`,
  `TestTheConfigurationParserReadsATypedMethodList`). The Python reference accepts port 0 and the
  malformed escape.
- **Documentation:** the goroutine guarantee now names the platform launcher's wait, the CHANGELOG
  says a connection closing before a whole head is closed without an answer, and the README and
  FAQ say the URL is not printed when `Prompt` is set.

Not changed in that round, with the reason on the thread: the accepted tab's 60-second wait for
its page, which the porting brief bounded then, and `Prompt` running on the calling goroutine (the
reference calls its prompt synchronously, as the print it replaces).

## Fixed from CodeRabbit's second review of #90 (final-contract commit)

- **Redaction recompiled a pattern per string and could not bound its work** (`scrubText`). The
  new `secretScrubber` (`browser_login.go`) is built once per answer, uses no regular expression,
  finds each value's next occurrence once (linear per value), and an answer over
  `maxRefusedAnswerBytes` (1 MiB) or with more than `maxRefusedAnswerTokens` (64) distinct tokens
  is omitted rather than echoed (`TestALargeOrTokenStuffedAnswerIsRedactedOrOmitted`).
- **A token carrying `[redacted]` escaped redaction**, since scrubbing split on the marker first.
  A match is now skipped only when it lies wholly inside an existing marker
  (`TestATokenThatCarriesTheMarkerIsStillRedactedWhole`). The reference's `_scrub` splits first
  and has the same gap.
- **An oversized `HEAD` got a 400 with a body** (`handle`, `readRequestHead`;
  `TestAnOversizedHeadRequestGetsHeadersAndNoBody`). The reference sends a body there too.
- Docs and hygiene: `BrowserLoginFailedError` documents `access_denied` sent with another error
  (`TestADeniedCallbackWithAnotherErrorFailsAsAccessDenied`); two listener tests close their
  listener on an early failure; the parity reason says 119 cases; the README says an empty
  `Scopes` leaves `scope` to the API's default.
- Answered, not changed (cross-SDK contract): hexadecimal hosts such as `0x100000000` stay usable,
  as the reference's `_real_host` has them, and the producer's own release gate is the Python
  checker's.

## Ported from the reference's final round (39e31d8)

The brief's "What changed since 49744ee385bf" table, each row with its vector cases or a test
mirroring the Python one it names; every row with an observable behaviour was checked by reverting
it and seeing its test fail:

1. No control-plane request leaves the API's origin (`sendRequest` in `control.go`, `urlOrigin`):
   `TestNoRequestLeavesTheAPIOrigin`, `TestTheExchangeNeverLeavesTheAPIOrigin`. Go appends a path
   to `APIURL` instead of joining it, so the reference's `/https://...` paths stay on the API's
   host here; what the check stops is a hand-built `APIURL` without its trailing slash.
2. `token_endpoint`: no colon, whole escapes only (`usableTokenEndpoint`, `wholeEscapes`): five
   `config` cases.
3. `authorization_endpoint` openable: port 1-65535, host as written (`dashboardHost`): nine
   `config` cases.
4. Only RFC 6749's codes kept from a callback (`oauthErrors` in `loopback.go`): three `callbacks`
   cases and `sign_ins/an error that repeats the state never reaches the error`.
5. Only a missing device name gets the default (`DeviceName *string`): `sign_ins/an empty device
   name keeps the hostname off the consent page`, `chooser/an empty device name is not sent to a
   device login either`.
6. No 60-second bound on the accepted tab (`handle`): `TestTheAcceptedTabWaitsAsLongAsTheSignInTakes`,
   `TestClosingTheListenerAnswersATabThatIsStillWaiting`. Like the reference's, a 300 ms test
   cannot tell a 60-second bound from none, so this row was not checked by reverting it.
7. HEAD answers with headers and no body (`loopbackResponse`): `TestAHeadRequestGetsTheHeadersAndNoBody`.
8. Redaction before formatting, one pass, longest first, never inside `[redacted]` (`scrubText`,
   `redactExchangeAnswer`): `TestAMessageCutToLengthKeepsNoPartOfASecret`,
   `TestScrubbingIsOnePassLongestFirstAndLeavesItsMarkerAlone`,
   `TestATransportFailureDuringTheExchangeCarriesNothingOfTheRequest`.
9. Drain before closing (`reply`: `CloseWrite`, then at most 2 s / 1 MiB): `TestAnEarlyAnswerIsNotLostToAReset`,
   `TestDrainingAConnectionIsBounded`.
10. Wording: README, CHANGELOG and the package comment say a link or code sent to someone on
    another computer delivers nothing to the sender.

## Verified in 0.14.0 (chat apps)

- Secrets stay out of output: `SecretValue` (`chat_apps.go`, `type SecretValue`) prints the marker
  for every fmt verb, JSON, text and slog, including inside caller structs with an unexported field
  (`TestSecretValuePrintsTheMarkerEverywhere`). Request bodies carry the value and errors do not
  (`TestChatAppSecretsReachOnlyTheRequestBody`, `TestChatAppTransportFailureNamesNoSecret`).
- `APIError.Fields` (`errors.go`, `problemFieldNames`) reads strings only, top level first, then an
  object `detail` (`TestProblemFieldNamesFollowTheCodeRules`); the shared api-error vectors still
  pass (`api_error_vectors_test.go`), and `APIError.GoString` still leaves `Problem` out.
- Plan and auth mapping is unchanged for the bridge routes: 402 and 403 `plan_limit` match `ErrPlan`,
  401 and 403 "Insufficient scopes" match `ErrAuth`, 429 sets `RetryAfter`
  (`TestChatAppRefusalsCarryCodeFieldsAndTheUsualKinds`).

## Known issues and debt

- **An `Opener` that never returns keeps its goroutine.** `BrowserLogin` calls
  `BrowserLoginOptions.Opener` on its own goroutine (`openWith` in `control.go`) and does not wait
  for it, since a console browser can hold the call until it exits; Go cannot stop it. The default
  opener (`openBrowser`) returns once the process has started, and its `cmd.Wait` goroutine lives
  as long as the launcher process, as it always has for device login.
- **`ParseNativeSignInConfig` reads the dashboard address with `url.Parse`**, which refuses a path
  with a malformed escape (`https://dash.example/%zz`) that Python's `urlsplit` accepts. Go then
  calls the configuration unusable, the safe side; no vector or API answer has such an address
  (`usableAuthorizationEndpoint` in `browser_login.go`).
- **`*BrowserLoginFailedError` is Go's own type.** The reference raises its API error with no
  status and the page's error as `code`; Go's `APIError.StatusCode` is an `int` with no "none", so
  a callback without a code is a separate type that matches `ErrAPI` (`browser_login.go`).
- **Unbounded JSON reads.** `ControlPlane.send` calls `sendWithin` with no cap (`control.go`), so JSON
  responses are read whole. `GetBridgeAvatar` passes a 4 MiB cap (`maxBridgeAvatarBytes` in
  `chat_apps.go`, `TestChatAppAvatarReadIsBounded`). See SUGGESTIONS.md.
- **Fixed in this change:** `send` used to drop the `io.ReadAll` error, so a body cut short was
  returned as complete. It is now an `*APIError` "incomplete response body"
  (`TestChatAppBodyCutShortIsNotAnAnswer`).
- **`Fields` only on parsed errors.** `APIError.refusal()` reads `Code` from `Problem` for a
  hand-built error; `Fields` is set only by `apiErrorFromResponse` (`control.go`). Hand-built errors
  carry no `Fields`.
- **SecretValue equality.** The value sits behind a pointer so fmt cannot print it through an
  unexported field; as a result two `SecretValue`s made from the same text are not `==`
  (documented on the type).
- **Older API releases.** The connectors route, `PUT .../secrets` and the bridge's `connector`,
  `settings` and `secrets_set` members are live since 2026-11-03 (checked against the deployed
  OpenAPI document). `Bridge.Connector` stays a pointer and the others decode as empty, so the SDK
  still reads an older answer (`TestBridgeKeepsUnknownValuesAndToleratesMissingOptionals`).

## Fixed

- **Stuck home handlers and replies left a goroutine per request** (CodeRabbit on #69). Fixed on 2026-11-08 (Unreleased): `answerHomeRequest` and `runHomeHandler` in `home.go` count the handlers and the replies still running past their time (`homeBounds`, `homeRun`); at four of either, a request is answered `timeout` without starting a handler, or no reply is started and the call returns `ErrTimeout`. Replies are counted per subscription, or per `Replier` for calls on their own (`replierOverruns`, `replierKey`). Tests: `TestHandlersThatNeverReturnCannotLeaveAGoroutinePerRequest`, `TestRepliesThatNeverReturnCannotLeaveAGoroutinePerRequest`, `TestAStuckReplierHoldsUpOnlyItsOwnAnswers`, `TestStuckAndWorkingReplierValuesOfOneTypeAreCountedApart`, `TestAReplierThatCannotBeComparedIsNotCounted`, `TestASubscriptionCountsItsOwnStuckHandlers`, and `TestHandlersThatHonourTheirTimeAreNotLimited`, which checks that handlers honouring their context are not capped (`home_link_test.go`).
- **`UsualForm` differed from the Python reference on two kinds of tag** (found 2026-11-03, raised again by CodeRabbit's singleton item on #65). Fixed on 2026-11-08 (Unreleased) in `UsualForm` (`language_matching.go`): an empty subtag (`"en-"`, `"en--US"`, `"en-US-"`) has no usual form, and a language known through its macrolanguage keeps its own code (`"arb"` to `arb-eg`, `"cmn"` to `cmn-cn`). Pinned in `usual_form_test.go`; a run of both implementations over 4,453 tags found no difference. Dangling singletons (`"en-u"`, `"en-x"`) matched the reference before and still do.
- **`ListedIn` was nil on the names-only fallback** (CodeRabbit on #65). Now `[]` (`inventoryFromNames` in `intents.go`), as in the reference, which leaves `listed_in` empty when nothing was listed by manifest; `TestTheFallbackListsNamesAndSaysWhatWasRefused` checks both the slice and the JSON.
- **`UsualForm` suppressed its own retry for `en-US`** (CodeRabbit on #65). Fixed in d61624f (#66, v0.10.4): byte comparison in `UsualForm` (`language_matching.go`), pinned in `usual_form_test.go`. The CHANGELOG entry was missing and is added now.
- **`%#v` printed `APIError.Problem`** (CodeRabbit on #68). Fixed in 5715299 (#70): `APIError.GoString()` in `errors.go`, tested in `api_error_vectors_test.go`.

## Open

- **Drop the older reference digest** (`57c7e71f6456…`) from `contracts/sdk-parity.json` once the
  Python SDK's `main` carries `6dfb3bb31ac7…` (thalovant/thalovant-python-sdk#113).
- **The Rust port's `usual_form` still answers the way Go did** on the two kinds of tag above (noted 2026-11-03). No shared vector covers `usual_form`, so the parity gate sees no difference; see SUGGESTIONS.md.
- **The home-goroutine bound is Go's own.** The reference caps plain handlers at four threads running at once; Go caps only the handlers and replies still running past their time, so handlers that honour their context are never refused. The count is checked when a request arrives, so requests already running when the fourth runs over can still add to it before new ones are refused. A `Replier` value that cannot be compared (a struct holding a slice) is not counted for calls of `AnswerHomeRequest` on their own, since it cannot be told apart from another value; pointers, which `Client` and `HubSession` are, always are.

**Managed hub recovery.** The recovery path accepts only a matching request ID with the explicit interim flag. It never sends a second command.
