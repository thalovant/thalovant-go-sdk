# Quick Facts

| Item | Value |
| :--- | :--- |
| Module | `github.com/thalovant/thalovant-go-sdk` (package `thalovant`) |
| Version | 0.17.21 (`VERSION` and `const Version` in `version.go`, kept equal by `TestVersionMatchesVersionFile`; the Auto Release workflow bumps both for a patch release) |
| Go | 1.26.9 or newer (`go.mod`) |
| Data-plane entry points | `NewClient`, `NewClientFromConfig`, `Client.Ask`, `Client.Intents`, `HubSession` |
| Control-plane entry points | `NewControlPlane`, `NewDefaultControlPlane`, methods on `*ControlPlane` (`control.go`, `connections.go`, `hub_skills.go`, `chat_apps.go`, `browser_login.go`) |
| Sign-in entry points | `InteractiveLogin` (chooser), `BrowserLogin` (browser, PKCE on a loopback redirect), `LoginWithBrowser` (device login, unchanged), `BeginDeviceLogin`/`PollDeviceLogin`, `RevokeAPIToken` |
| Redirects | never followed: `withoutRedirects` (`transport.go`) for each HTTPS polling request, on any `HTTPClient`, also one assigned after `Connect`; `ControlPlane` the same (`control.go`); the WebSocket dialer and MQTT follow none. A 3xx is `ErrConnection` (hub) or `ErrAPI` (API), without the new address |
| Errors | `*APIError` (`StatusCode`, `Code`, `ProblemDetail`, `Problem`, `Fields`, `RetryAfter`); `ErrAPI`, `ErrAuth`, `ErrPlan`, `ErrRateLimited` (429), `ErrAPIUnreachable`; `ErrCleartextRefused` (kind of `ErrConnection`) (`errors.go`) |
| API error reading (0.17.9) | `ProblemDetail`: body `detail`, else object `detail`'s `detail`, else body `message`, else object `detail`'s `message`; `Fields`: a top `fields` list wins even empty; intercom routes (`/v1/hubs/{id}/intercom...`) drop `input`/`ctx` at any depth from the body (`apiErrorForRoute`); an unreachable API keeps no cause |
| Printing an `*APIError` | every `fmt` verb prints `Error()` (`%#v`: `GoString`); `json.Marshal` writes a 422's echoed `input`/`ctx` as `[omitted]` (0.17.7); `Problem` keeps the whole body |
| Cleartext WebSocket | `ws://` is refused unless the host is `localhost`, in `127.0.0.0/8` or `::1` (not `::ffff:127.0.0.1`): `ErrCleartextRefused`, a kind of `ErrConnection`, "refusing ws:// to <host>: ...", before any dial; `HubSession.Run` returns it at once, a question does not wait (`authorizedWSSURL`, `isLoopbackHost`, `transport_wss.go`). Opt in: `WSSTransport.AllowCleartext`, `ClientOptions.AllowCleartext` (bool, default false). `wss://` unchanged. Python: `allow_cleartext`. Tests: `wss_cleartext_test.go` |
| Connections of an account | `ControlPlane.ListClients(ctx, ClientListOptions{HubID, Limit, Cursor, OwnerID, IncludeSpec *bool}) (map[string]any, error)` -> `GET /v1/clients?limit=100[&hub_id=][&cursor=][&owner_id=][&include_spec=false]`, bearer token; raw JSON object, no typed page (`connections.go`; Python `list_clients`). Also `GetClient`, `DeleteClient`. Tests: `list_clients_test.go` |
| Who is signed in | `ControlPlane.GetProfile(ctx)` -> `GET /v1/users/profile` (0.17.7) |
| Parity audit | 2026-12-14: every capability acknowledged against `e1c20e173380`; report `SmartGic/audit/SDK_PARITY_2026-12-14.md` |
| Ask outcomes | `ErrNoReply` (hub finished with nothing said; kind of `ErrTimeout`, `HubSession` keeps the link), plain `ErrTimeout` (hub never finished, no speech and no failure event), `*UnansweredError`, `*PolicyDeniedError` |
| Sleep, new network | `HubSession.Run` replaces its link after a new network or a sleep of more than about 20 s (`moves.go`); measured on one computer: 1 to 3 s |
| Calls of one session | one at a time; `HubSession.Reply` goes beside a question |
| Validation | `test -z "$(gofmt -l .)"`, `go vet ./...`, `go test -race -count=1 ./...` |
| Parity contract | `contracts/sdk-parity.json`, checked by the Python SDK's `scripts/check-sdk-parity.py --consumer thalovant-go-sdk`; reference digests accepted (latest `8fffb9096b07…`, a redirect refused on a session the caller supplies too, Python #145; before it `9204bba5f275…`, no `ws://` to another machine, and `ebc9e9832711…`, a session follows a sleep and a new network): `8687c8429e28…` (connector-connections candidate), `57c7e71f6456…` and `6dfb3bb31ac7…` (browser-login final candidate, Python 39e31d8) |
| Conformance results | `contracts/conformance-results.json`, written by `THALOVANT_CONFORMANCE_OUT=contracts/conformance-results.json go test ./...` |

## Browser sign-in (`browser_login.go`, `loopback.go`)

| Item | Value |
| :--- | :--- |
| Methods on `*ControlPlane` | `BrowserLogin(ctx, BrowserLoginOptions) (map[string]any, error)`, `InteractiveLogin(ctx, InteractiveLoginOptions) (map[string]any, error)` |
| `LoginMethod` | `LoginMethodAuto` (`"auto"`, default), `LoginMethodBrowser` (`"browser"`), `LoginMethodDevice` (`"device"`) |
| Options | `Scopes`, `DeviceName *string` (nil is the default name, `new("")` sends none), `OpenBrowser *bool` (nil is true), `Timeout`, `Prompt func(url string)` (browser only), `Opener func(url string)`, `Method` (chooser only) |
| Routes | `GET /v1/auth/native/config` (no auth; 404 = no browser sign-in), `POST {token_endpoint}` with exactly `code`, `code_verifier`, `client_id`, `redirect_uri` |
| Redirect | `http://127.0.0.1:<port>/callback` (`LoopbackRedirectURI`, ports 1024-65535), listener on `127.0.0.1:0` (`tcp4`), `SO_EXCLUSIVEADDRUSE` on Windows |
| Constants | `SDKClientID = "thalovant-sdk"`, `LoopbackCallbackPath = "/callback"`, `DefaultBrowserLoginTimeout = 300s`, `MaxDeviceNameLength = 120` (code points) |
| Helpers | `CanOpenBrowser(env, platform)`, `ParseNativeSignInConfig`, `NativeSignInConfig`, `BrowserAuthorizationURL`, `BrowserAuthorization`, `NewState` (24 bytes), `NewVerifier` (64 bytes), `ChallengeFor`, `DefaultDeviceName` (`thalovant-go-sdk on <hostname>`) |
| Errors | denied: `ErrDeviceAccessDenied` / `*DeviceLoginDeniedError`; timeout: `ErrDeviceCodeExpired` / `*DeviceLoginExpiredError` (both with nil `APIError`); no code: `*BrowserLoginFailedError` (`Code`); exchange refused: `*APIError` 400 `invalid_grant` |
| Parity capability | `browser-login`; vectors `testdata/browser-login-vectors.json` (119 cases, sha256 `b0c73f808c4f…`, Python 39e31d8) |
| Tests | `browser_login_vectors_test.go` (every vector case, plus the 24 callbacks through a real listener), `browser_login_test.go` (prints, opener goroutine, listener edges, goroutine accounting, secrets) |

## Intercom (`intercom.go`; 0.16.0; scopes `intercom:read`, `intercom:send`, `intercom:urgent`, `hubs:write`)

Announce-only text spoken aloud on a hub's speakers. Not a certified safety system; the API does not store the text (keyed hash and length only). Named `Announce` / `*Intercom*`: the mesh already has an `intercom` frame.

| Call | Endpoint | Returns |
| :--- | :--- | :--- |
| `GetIntercomSettings(ctx, hubID)` | `GET /v1/hubs/{id}/intercom/settings` | `IntercomSettings` |
| `SetIntercomSettings(ctx, hubID, enabled)` | `PUT /v1/hubs/{id}/intercom/settings` | `IntercomSettings` |
| `ListIntercomSpeakers(ctx, hubID)` | `GET /v1/hubs/{id}/intercom/speakers` | `IntercomSpeakerList` (`Items` with `Kind`, `CanPlay`; `PolicySynced`, `UnavailableReason`) |
| `UpdateIntercomSpeaker(ctx, hubID, clientID, IntercomSpeakerUpdate)` | `PATCH /v1/hubs/{id}/intercom/speakers/{client_id}` | `IntercomSpeaker` |
| `Announce(ctx, hubID, AnnounceOptions)` | `POST /v1/hubs/{id}/intercom/announce` (urgent needs `intercom:urgent` too) | `Announcement` (`Replayed`; deliveries have `Detail`) |
| `GetAnnouncement(ctx, hubID, id)` | `GET /v1/hubs/{id}/intercom/announcements/{id}` | `Announcement` |
| `CancelAnnouncement(ctx, hubID, id)` | `POST /v1/hubs/{id}/intercom/announcements/{id}/cancel` (`intercom:send`; 409 `not_cancellable`, `AnnouncementStatus()`) | `Announcement` (`Status` `cancelled`, optional `HubConfirmed *bool`) |
| `ListAnnouncements(ctx, hubID, AnnouncementListOptions)` | `GET /v1/hubs/{id}/intercom/announcements` | `AnnouncementList` |

- Typed refusals (`errors.go`; constants `IntercomCode*`): `ErrUrgentScopeRequired` (kind of `ErrAuth`), `ErrUrgentBusy` (kind of `ErrRateLimited`; `UrgentScope()`), `ErrSkillNotInstalled`, `ErrNotASpeaker` (`SpeakerKind()`, `NotSpeakers()`), `ErrReservedName`, `ErrHubLocked`, `ErrImpersonationNotAllowed`, `ErrTooManyTargets` (`Matched()`), `ErrIntercomUnavailable` (`Reason()`) and `ErrIntercomPlatformDisabled` (kinds of `ErrIntercomDisabled`), `ErrIntercomNotConfigured`, `ErrManagedClient` (`RefusedClientRefs()`). Text rule: trimmed, 1-280 runes, no `<` `>`, control, bidi/format characters, invalid UTF-8, private use or separators (no NFC: a documented deviation); DND on needs a valid IANA timezone and `Start != End`; at most 50 names of 1-64 characters per target list; `Lang` a language tag; the key at most 128 printable ASCII characters.
- Errors (`errors.go`): `ErrIntercomDisabled`, `ErrHubUnreachable` (502; the text may or may not have been spoken; `APIError.AnnouncementID()` names the `failed` record: read it before sending again, and use a new key), `ErrNotCancellable` (409), `ErrRateLimited`, matched with `errors.Is` on the `*APIError`; the plan error `ErrPlan` is HTTP 402 or 403 `plan_limit`.
- `Announce` with `Wait` polls `GetAnnouncement` (`intercom:read`, which `intercom:send` implies); a failed poll returns the accepted `Announcement` with the error.
- `IntercomDNDUpdate.Enabled` is a required `*bool` (the API replaces the whole DND setting).
- Idempotency: one fresh key per announcement (`thalovant.NewRequestID()` or a UUID); the same key replays the stored result (`Idempotency-Replayed: true`) and never re-sends (a replayed `failed` stays `failed`). Ids (hub, client, announcement) that are `.`, `..`, empty or hold `/ ? #`, a backslash or a control character are refused before any request (`validIntercomID`, `intercom.go`). `AnnounceOptions` redacts its text under every `fmt` verb and `log/slog`. No request timeout is set by the SDK.

## Chat apps (`chat_apps.go`)

| Method on `*ControlPlane` | Route | Answers |
| :--- | :--- | :--- |
| `ListChatAppConnectors(ctx)` | `GET /v1/bridges/connectors` | `[]ChatAppConnector` |
| `GetBridgeNetworks(ctx, hubID)` | `GET /v1/bridges/networks?hub_id=` | `BridgeNetworks` (`Networks`, `Allowance`) |
| `ListBridges(ctx, BridgeListOptions)` | `GET /v1/bridges?hub_id=&owner_id=&limit=` | `[]Bridge` (limit 1-500) |
| `CreateBridge(ctx, BridgeCreate)` | `POST /v1/bridges` | `Bridge` (201) |
| `GetBridge(ctx, id)` | `GET /v1/bridges/{id}` | `Bridge` |
| `UpdateBridge(ctx, id, BridgeUpdate)` | `PATCH /v1/bridges/{id}` (`If-Match` when `ETag` is set) | `Bridge` |
| `ReplaceBridgeToken(ctx, id, SecretValue)` | `PUT /v1/bridges/{id}/token` | `Bridge` |
| `ReplaceBridgeSecrets(ctx, id, map[string]SecretValue)` | `PUT /v1/bridges/{id}/secrets` | `Bridge` |
| `ListBridgeChats(ctx, id)` | `GET /v1/bridges/{id}/chats` | `BridgeChatList` |
| `SendBridgeTestMessage(ctx, id, chatID)` | `POST /v1/bridges/{id}/test` | `BridgeTestResult` |
| `GetBridgeAvatar(ctx, id)` | `GET /v1/bridges/{id}/avatar` | `BridgeAvatar` (`Content`, `ContentType`) |
| `DeleteBridge(ctx, id)` | `DELETE /v1/bridges/{id}` | `error` only (204) |

- String enums (unknown values kept): `BridgeState`, `BridgeSessionScope`, `BridgePhase`, `BridgeStatusReason`, `BridgeStatusSource`, `BridgeHoldReason`, `ChatAppStatus`, `ChatAppHelper`.
- `SecretValue`: `NewSecretValue`, `Reveal`, `IsZero`; prints `[REDACTED]` (fmt, JSON, text, slog).
- Redaction (`redaction.go`): `BootstrapIdentityResult`, `Identity`, `MqttBrokerCredentials`, `SelectedHubEndpoint` (its URL login), `ControlPlane`, `APIToken`, `DeviceAuthorization`, `NativeSignIn` and `ClientContextOptions` print `[REDACTED]` for secrets under every fmt verb and `log/slog`; `json.Marshal(result)` is `Summary(false)`; `json.Marshal(result.Identity)` keeps the values (identity file), and so does any of these types except the result inside a map, slice or struct logged with `slog.JSONHandler`: log `identity.Summary()` there.
- Tests: `chat_apps_test.go` (16 tests).
- `GetBridgeAvatar` reads at most 4 MiB; a body cut short is an `*APIError` ("incomplete response body") on every control-plane call.

**Managed hub recovery.** `Ask` normally waits 12 seconds. Only a matching recovery notice before any answer grants up to 45 additional seconds once. An explicit `RequestOptions.Timeout` or cancellation still limits the call: on a `HubSession` it covers the whole call, the wait for the session's other calls and for the link included. Closing a link that failed can add up to the client's `ConnectTimeout`. The client never repeats the command.

## Sends and the hub's word on a link (`hub_link.go`, `transport_wss.go`; 0.17.16)

| | |
| :--- | :--- |
| Fire-and-forget sends | `Client.Emit`, `Reply`, `SendUtterance`, `SendAction`, `SendCode`, `Propagate`, `Escalate`, `Broadcast`; `Conversation.SendUtterance`, `SendAction`, `SendCode`; `HubSession.Emit`, `HubSession.Reply` |
| `nil` means | the frame was written once and the hub is known to hold the session |
| The hub holds the session when | the handshake was KK; or the hub sent a frame that decrypted; or the link is still open `DefaultHubSettle` (750 ms) after the handshake |
| First send on a silent XX link | returns about 775 ms after the handshake (750 ms + `settleConfirm` 25 ms) |
| Ping of this SDK (`ping.go`, 0.17.19) | after 20 s with nothing heard; no answer within 10 s ends the link with `ErrConnection` ("the hub stopped answering"); WebSocket only |
| WebSocket pings from the hub | are not the hub's word, and do not delay the end of the window |
| Close 1000, 1008 or no status before any hub frame | after XX: `*ClientKeyRejectedError` (`ErrClientKeyRejected`, `ErrHubRefused`, `ErrConnection`); otherwise `ErrHubRefused` |
| Any other close before the hub's word | `ErrConnection` |
| Caller's context ends during the wait | `ErrTimeout`; the link stays up; nothing is written again |
| Caller's own `Close` during the wait | `nil` when nothing was heard from the hub; a refusal or a drop already read is returned |
| Longest wait | the caller's context, and 5 s (`hubSettleLimit`) |
| `Client.Healthcheck()` | waits for the same signals; a refused link reads not connected, refusal in `LastError` |
| `Client.HealthcheckContext(ctx)` | the same, with the refusal as the error; unconfirmed link: `HandshakeComplete: false`, "not confirmed" |
| Not waited for | `Connect`, `Ask`, `Query`; HTTP polling; MQTT; a transport of your own |
| Tests | `sent_means_accepted_test.go`, `hub_link_test.go` |
