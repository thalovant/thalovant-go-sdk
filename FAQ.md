# FAQ

**What happens to a question when the connection drops?**
If the link was up and drops, `Client.AskWithOptions()` (`client.go`, `question.go`) waits up to 6 seconds (less if the caller's timeout is shorter) for it to come back and sends the question then. If the link goes after any part of the question was written, the call fails and the question is not sent again: it may already have run. Ask again only if running it twice is harmless.

## Why does `Connect` say "refusing ws:// to <host>"?
The hub access key is part of the WebSocket URL. Over `ws://` it is not encrypted, so anyone between you and the hub can read it. The SDK therefore refuses a `ws://` endpoint unless the host is `localhost`, in `127.0.0.0/8` or `::1`, with `ErrCleartextRefused` (a kind of `ErrConnection`), before anything is sent. Give the identity a `wss://` endpoint. If the hub has none and you trust the network, set `AllowCleartext`: `transport.AllowCleartext = true` on a `WSSTransport`, or `NewClientWithOptions(identity, ClientOptions{AllowCleartext: true})`. `HubSession.Run` returns this error at once and does not dial again, and a question does not wait for the link. A hostname that points at your own machine is not loopback here, and neither is `::ffff:127.0.0.1`: only `localhost` and the addresses above are. Code: `authorizedWSSURL` and `isLoopbackHost` (`transport_wss.go`), `HubSession.runWatching` (`session.go`); tests: `wss_cleartext_test.go`.

## Does the SDK follow an HTTP redirect?
No. The hub address of HTTPS polling has the access key in it, and API requests carry the token, so a 3xx answer is an error (`ErrConnection` for the hub, `ErrAPI` for the API) that names neither the key nor the new address. That holds for an `http.Client` of your own, with any `CheckRedirect`, also one assigned to `HTTPTransport.HTTPClient` after `Connect` (0.17.22 and later): the SDK sends through a copy and leaves yours alone. The WebSocket link and MQTT follow none either. Use the hub's own address.

## What happens when the computer sleeps or changes network?
`HubSession.Run` replaces the link after a new network, or after a sleep of more than about 20 seconds. In tests on one computer that took 1 to 3 seconds; a real network can take longer. It waits for a question under way to end first. A question already sent is left to its own timeout and is never sent again. A session nobody runs is not watched. Code: `moves.go`, `HubSession.runWatching` and `HubSession.leaveBehind` (`session.go`); tests: `moves_test.go`.

## What if the hub disappears while my computer stays where it is?

The WebSocket link asks the hub for a sign of life after 20 seconds of silence, and ends when nothing comes back within 10 (0.17.19 and later). `HubSession.Run` then dials again; without it, the next call finds the link closed. MQTT and HTTPS polling do not use this ping. Code: `ping.go`; tests: `ping_test.go`.

## Can I answer the hub while a question is under way?
Yes, with `HubSession.Reply`: since 0.17.18 it does not wait for an `Ask` of the same session. `Emit` and a second `Ask` still wait their turn.

## Can logging an `*APIError` write what the person typed or said?
Not since 0.17.7. On most routes, a 422 from the API echoes the request in `errors[].input` and `ctx`. Every `fmt` verb on the error prints the `Error()` line, `%#v` prints `GoString`, and `json.Marshal` (and so `log/slog`'s JSON handler, also for an error nested in a struct) writes those members as `[omitted]`. `Problem` still holds the whole body, so do not log `Problem` itself (on an intercom route it holds no `input` or `ctx`: they are removed before the error is made, since 0.17.9). Read `Code`, `ProblemDetail` and `Fields`.

## `ProblemDetail` is empty but the intercom refusal has a sentence. Where is it?
Since 0.17.9 `ProblemDetail` reads the body's `message` when there is no `detail` sentence, at the top and then inside an object `detail`: `urgent_scope_required` and `intercom_urgent_busy` carry theirs there. A `detail` sentence still wins. `Error()` still prints the bounded line.

## `Fields` is empty although an object `detail` lists some. Why?
A `fields` list at the top of the body wins even when it names nothing (the API said none). The list inside an object `detail` is read only when the top has no list.

## Does a sign-in callback on another port count?
No. `NativeSignIn.CodeFrom` matches scheme, host, port and path. A default port (80 for http, 443 for https) written out or left out is the same address; `127.0.0.1:41235` is not `127.0.0.1:41234`.

## Does `Summary(false)` show a password written in a hub URL?
No (0.17.9). `user:password@` is cut from every URL string in `default_master`, `selected_endpoint`, `data_plane_endpoints` and the `hub` and `client` maps, also from a value that does not parse and from `//user:pw@host`. The host is kept as written, the query and the fragment too. `Summary(true)` keeps the other URLs as written, but not `data_plane_endpoints`: those lose `user:password@` there too. Read `Identity.DataPlaneEndpoints` for the values as stored. `Identity.String` (so `%v`, `%+v`, `%#v` and `slog`) prints `default_master` the same way; `json.Marshal(Identity)` is the identity-file form and keeps it as stored.

## How do I show who a program is signed in as?
`cp.GetProfile(ctx)` reads `GET /v1/users/profile` and returns the account (`id`, `email`, `display_name`, `role`, `plan`, `scopes`). It works with an API token, and a 401 matches `ErrAuth`.

## Is intercom a safety system, and why is there no `Intercom()` method?
It is announce-only text spoken by each speaker's own text-to-speech, and **not a certified safety system**: it does not replace smoke or CO alarms, medical alert devices or emergency services. The mesh already has an `intercom` frame, so the HTTP calls are `Announce`, `GetAnnouncement`, `ListAnnouncements` and `*Intercom*`. The API does not store the text (a keyed hash and the length only), and intercom does not record or store speech; while an alert sounds it only checks whether a reply is an acknowledgement.

## Why did `Announce` with `Wait` return an error after the announcement was accepted?
`Wait` polls `GetAnnouncement` (`intercom:read`, which `intercom:send` implies); a poll can still fail on a 429 or the network. `Announce` returns the accepted `Announcement` (its `ID` is set) with the error. Create a fresh `IdempotencyKey` (`thalovant.NewRequestID()`) **before** the first call and keep that exact key (a new key is a different attempt and can announce twice), then call again with it and `Wait` false: the POST replays the stored announcement, with its `ID`, makes no status read and does not say it twice (with `Wait` true the repeat call polls again and can fail the same way). If the first call had no key, nothing can replay it: find the announcement with `ListAnnouncements` (newest first) before sending again.

## Why did my second announcement say nothing, and the result is the first one?
The same `IdempotencyKey` replays the stored announcement (`Idempotency-Replayed: true`) for 24 hours and never sends again, whatever its status. You reused a key (or a constant like `"dinner"`). Use a fresh `thalovant.NewRequestID()` per announcement you mean to send; to send the same text again on purpose, use a new key.

## `Announce` returned `ErrHubUnreachable`. Can I send again with the same key?
Not to send again: a replayed `failed` announcement stays `failed`. The hub may have spoken it, and a `failed` record is not proof that it did not. Read `GetAnnouncement(ctx, hubID, apiErr.AnnouncementID())`, weigh the risk of saying it twice, and use a new key only when you choose to send a second attempt.

## How do I stop an urgent announcement that is repeating?
`CancelAnnouncement(ctx, hubID, announcementID)` (`intercom:send`; the owner, a manager, a plain member or an administrator, an impersonated session too): status `cancelled`, `HubConfirmed` false when the hub could not confirm. Only while `sending`, else `ErrNotCancellable` (409). Other controls: the hub's switch, the platform kill switch, a speaker's `Receive`, and somebody acknowledging by voice.

## Why is `GetAnnouncement(ctx, hubID, "..")` refused?
An id that is `.`, `..`, empty, or holds `/`, `?`, `#`, a backslash or a control character is refused before any request: a dot segment would change the route.

## Does printing `AnnounceOptions` show the text?
No. `AnnounceOptions` redacts the text (`<N chars>`) under every `fmt` verb and in `log/slog`; the request still carries it.

## Why does an urgent `Announce` return `ErrUrgentScopeRequired`?
An urgent announcement (and so every `Repeat`) needs the scope `intercom:urgent` in addition to `intercom:send`; nothing implies it. Nothing was spent: no rate token, no hub call. Sign in again with the scope (a paid plan), or send a normal announcement. `errors.Is(err, ErrAuth)` holds too.

## Why is a Home Assistant link in the speaker list, but `Receive: true` fails with `ErrNotASpeaker`?
A connection that cannot play speech (`CanPlay` false: `home_assistant`, `developer` and `embedded` unless its owner declared `spec.intercom.can_play: true` on the connection) is listed so it can be greyed out, but it cannot receive and is never part of `all`, a room or a group.

## What does `Announcement.Replayed` mean?
The API answered with `Idempotency-Replayed: true`: this is the stored announcement for your key, nothing new was sent, whatever its status. Do not tell the person it was sent anew.

## Why does everything return `ErrIntercomPlatformDisabled`?
Intercom ships dark: until the platform operator turns it on, `GetIntercomSettings` reads `UnavailableReason` `"platform"` for every hub and every write and announcement is a 503 `intercom_disabled_platform`. Reads and `CancelAnnouncement` still work.

## Why does the Go SDK not normalise my text to NFC?
The standard library has no normaliser and `golang.org/x/text` is not a dependency, so the 280 characters are counted as sent. A text in decomposed form (`e` + U+0301) counts two; the API composes it before counting. Compose the text first (or use `golang.org/x/text/unicode/norm` in your own code) if you are near the limit.

## Why was nobody spoken to?
A speaker is skipped unless its `Receive` is true (`skipped_not_receiving`, even for urgent); a normal announcement is skipped inside quiet hours (`skipped_dnd`; urgent bypasses them); an offline speaker is `offline`. `errors.Is(err, ErrIntercomDisabled)` also matches `ErrIntercomPlatformDisabled` (the platform's switch) and `ErrIntercomUnavailable` (a kid or public hub), so check those two first: only when neither matches is it the hub's own switch, and only then is changing the hub's setting the fix. `DeliveryDelivered` is not "heard": there is no playback receipt.

## How do I sign a person in from a CLI or a desktop tool?

`ControlPlane.InteractiveLogin(ctx, thalovant.InteractiveLoginOptions{})`. On a machine with a browser it
signs in through that browser (`BrowserLogin`: PKCE on `http://127.0.0.1:<port>/callback`); over SSH, in
CI, or on Linux without `DISPLAY`/`WAYLAND_DISPLAY` it uses a device login (`LoginWithBrowser`). Both keep
the token on the `ControlPlane` (`AccessToken`, `TokenID`) and return the token answer.

## Why did InteractiveLogin use a device login on my desktop?

Either `CanOpenBrowser(nil, "")` is false (a non-empty `CI`, `SSH_CONNECTION` or `SSH_TTY`, even `CI=false`,
or no display on Linux and the BSDs), or `GET /v1/auth/native/config` did not answer a usable
configuration: an API older than browser sign-in answers 404, and a cleartext API URL (not https, not
loopback http) counts too. Pass `Method: thalovant.LoginMethodBrowser` to force the browser and see the
error.

## The browser did not open. What now?

Unless you passed `BrowserLoginOptions.Prompt`, the URL is printed to stdout as well (`Opening your
browser to sign in to Thalovant. If it does not open, visit:`); open it in a browser on the same
machine. With `Prompt`, nothing is printed and the URL goes to your function instead, so show it
there. A browser on another machine cannot reach
`127.0.0.1` here, which is the point: a link sent to somebody else delivers nothing to the sender.

## A stray tab hit the callback. Did it end the sign-in?

No. A request without this sign-in's `state` is a 400 and the wait goes on; anything but `GET /callback`
is a 404. Only the first callback with the right state is accepted.

## How do I show the URL myself, or open it with my own launcher?

`BrowserLoginOptions.Prompt` receives the URL instead of the printed message (nothing is printed then),
and `Opener` replaces the platform browser (it is called on its own goroutine, so a console browser can
hold it). `Prompt` is called on the calling goroutine and the timeout counts from its return, so return
once the URL is shown. Set
`OpenBrowser` to a false pointer to only show the URL.

## Which errors can a browser sign-in return?

`errors.Is(err, thalovant.ErrDeviceAccessDenied)` when the person denies, `ErrDeviceCodeExpired` when
nobody answers within `Timeout` (default 5 minutes), `*thalovant.BrowserLoginFailedError` when the browser
came back without a code, an `*APIError` with status 400 and `ProblemDetail` `invalid_grant` when the API
refuses the code, and `ctx.Err()` when `ctx` is done. A code is single-use: start a new sign-in instead
of retrying.

## How do I connect a hub to Telegram, Discord, Matrix, Mattermost or Twitch?

Read `ControlPlane.GetBridgeNetworks(ctx, hubID)` first: `Allowance.CanCreate` says whether the plan
has room. Then `CreateBridge` with a `BridgeCreate`: `Token` for Telegram, Discord and Mattermost,
`Secrets` (by key) for Matrix (`access_token`) and Twitch (`refresh_token`, `client_secret`), plus
`Settings` (Matrix `homeserver`, `user_id`; Twitch `bot_login`, `client_id`). The bridge starts in
setup and runs once `UpdateBridge` sets `Allowed`. See the README's "Chat apps" section.

## Why does CreateBridge fail before sending anything?

It needs a hub id, a connector, and exactly one of `Token` and `Secrets`. Both, neither, or an
empty token are refused locally with `ErrAPI`, as the API would refuse them.

## How do I pause or resume a bridge?

`UpdateBridge(ctx, id, thalovant.BridgeUpdate{Paused: new(true)})`, and `new(false)` to resume.
There is no separate route. Resuming answers 403 `plan_limit` while the plan's allowance is full.

## What does a 412 from UpdateBridge mean?

The `ETag` you sent is stale: somebody changed the bridge since you read it. Read it again with
`GetBridge` and retry with its `ETag`. Leave `ETag` empty to send no `If-Match`.

## Which settings or secrets did the API refuse?

`errors.As(err, &apiErr)` and read `apiErr.Fields`: the names (never the values) for
`bridge_settings_invalid`, `bridge_secrets_invalid` and the `bridge_url_*` codes.

## Can a token end up in a log?

Not through the SDK. `SecretValue` prints `[REDACTED]` for every fmt verb, `json.Marshal`,
`MarshalText` and `log/slog`, and errors never carry the request body. `Reveal` returns the value;
call it only where the value must leave your program.

## The API added a status reason my code does not know. Does decoding fail?

No. The enums are string types; an unknown value is kept as sent. Treat an unknown
`BridgeStatusReason` like `Starting`.

## Why does ListBridgeChats return no chats for Matrix?

Connectors without chat discovery answer `ManualEntry: true`. Type the ids yourself; they must
match the connector's `Targets.Pattern` (from `ListChatAppConnectors`).

## Does printing a `CreateClientIdentity` result leak the access key and password?

No. `fmt` (`%v`, `%+v`, `%#v`, `%s`, `%q`, `%d`) and `log/slog` print `[REDACTED]` for the secrets of a `BootstrapIdentityResult`, an `Identity`, a `ControlPlane`, an `APIToken` and the other secret-bearing types (`redaction.go`); the raw `Hub` and `Client` maps inside a result have their minted secrets replaced and `user:password@` stripped from URLs. JSON is different: only `json.Marshal(result)` is redacted (it encodes `Summary(false)`). `json.Marshal(result.Identity)` and `json.Marshal` of an `MqttBrokerCredentials` carry the real values, because that is the identity-file form: never marshal them into a log. For `log/slog`, an `Identity` is redacted as a direct attribute only; one nested in a map, slice or struct goes through `encoding/json` in `slog.JSONHandler` and keeps its secrets. The same is true of a nested `ControlPlane`, `APIToken`, `DeviceAuthorization`, `NativeSignIn`, `ClientContextOptions` and `MqttBrokerCredentials`; and `fmt` prints the secrets of any of them held in an unexported field of your own struct. Do not log such containers. Put `identity.Summary()` in them instead: it holds no access key, password or broker login, cuts `user:password@` from its URLs (the broker's too since 0.17.17) and replaces metadata whose key names a secret (since 0.17.17). `result.Client` is a plain map: `fmt.Println(result.Client)` prints what the API sent.

## My question timed out while another call was using the session. Was it sent?

No (0.17.17). A question whose `Timeout` runs out while it waits its turn, for the session, for the link or behind another send, is never written, and the link stays up for the others. One that was already being written may have reached the hub: check the outcome before you ask again. The same goes for a `RuntimeTransport` of your own: once it has the question the SDK cannot take it back, so a timeout does not prove that it was not sent.

**Managed hub recovery.** `Ask` normally waits 12 seconds. Only a matching recovery notice before any answer grants up to 45 additional seconds once. An explicit `RequestOptions.Timeout` or cancellation still limits the call: on a `HubSession` it covers the whole call, the wait for the session's other calls and for the link included. Closing a link that failed can add up to the client's `ConnectTimeout`. The client never repeats the command.

## Why does my first `Emit` on a new connection take about 750 ms?

Only on a WebSocket link that has just opened with a first-contact (XX) handshake, and only while the hub says nothing. The hub accepts this client's key by staying silent and refuses it by closing, so `Emit`, `SendUtterance`, `SendAction`, `SendCode`, `Reply`, `Propagate`, `Escalate` and `Broadcast` wait until the link has stayed open 750 ms after the handshake (`DefaultHubSettle`), or until the hub sends a frame, whichever is first. Later sends on the same link, a paired (KK) link, HTTP polling and MQTT do not wait. Before 0.17.16 the send returned at once, also when the hub was about to refuse the link.

## What does `nil` from `Emit` mean?

The frame was written and the hub kept the connection. It does not mean the hub acted on the event: a hub can take an event and drop or deny it without a word. Use `Ask` when you need the answer.

## `Emit` returned a `*ClientKeyRejectedError`. What now?

The hub pinned another key for this connection when it first connected, and closed the link when it saw this one. `KeyFolder` is the folder this client's key is in, `OtherKeyFolder` where another program reading the same identity may keep its own. Pair again, or point every program that uses the identity at the folder holding the key the hub trusts (`NoiseStateDir`). Sending again cannot fix it. The event was not delivered.

## `Emit` returned `ErrTimeout` and says the message was written. Was it sent?

The frame was written, and your context ended before the hub showed whether it kept the connection. The link is left up. The SDK does not write the frame again; whether to send again is yours to decide, knowing the hub may have taken the first one.

## How do I check that a connection is really usable?

`client.Healthcheck()` never reports a link the hub refused as up: on a link that has just opened it waits for the hub's word, at most until the end of the 750 ms window. `client.HealthcheckContext(ctx)` does the same with your context and returns the refusal as an error (`errors.Is(err, thalovant.ErrHubRefused)`); stop polling on it. A link that is up but not yet confirmed reads `HandshakeComplete: false` with "not confirmed" in `LastError`.
