# Protocol

Reference of the protocol between devices (`SPEC.md` §9). The complete schema is
`core/protocol/pb/hlekkr.proto`; this document describes the sequence of exchanges and the rules
that the schema does not state. The cryptography is described in `docs/CRYPTO.md`.

## Layers

1. **TCP**, port 22100 by default. A device that listens on all interfaces calls from its
   listening port (firewall traversal, below).
2. **Preamble**: 32 bytes from each side, which say who will be the TLS client (`CRYPTO.md` §2).
   Whoever accepts a connection sends its own only after checking the caller's.
3. **TLS 1.3**, key exchange `X25519MLKEM768` only, self-signed Ed25519 certificates on both
   sides (`CRYPTO.md` §2). No ALPN.
4. **Frames**: 4-byte big-endian length, then a protobuf `Message`. Maximum size 16 MiB
   (`protocol.MaxMessageSize`); the declared size is checked before any allocation. During
   authentication the limit is 16 KiB. A `Message` with no known body is a protocol error.
5. **Session**: authentication, then exchange of configurations and indexes, then block requests
   on demand.

## Firewall traversal

A firewall that refuses incoming connections (ufw on Omarchy) lets through the replies to
outgoing connections. Two devices that call each other at the same moment, each from its
listening port to the listening port of the other, therefore both get through: the connection
requests (SYN) cross, each firewall takes the other's for the reply to its own, and TCP
establishes a single connection, opened from both sides at once (simultaneous open, RFC 9293
§3.5). No firewall rule is then needed.

- A device that listens on all interfaces calls from its listening port (`SO_REUSEPORT`). If this
  address pair is still in use (previous connection in `TIME_WAIT`, one minute), the call leaves
  from an arbitrary port.
- For the calls to cross, each device calls as soon as it sees the other: an mDNS announcement
  from a known device that is not connected immediately triggers a new call. A discovery round (a
  query and an announcement, at startup then every minute) therefore makes both sides call at
  once. A call waits 10 s, during which TCP resends its request (after 1 s, 3 s, 7 s): the other
  side has time to call in turn.
- TCP no longer designates a server when both sides have called: the preamble decides.
- Limits: each side must know the address of the other, hence be on the same local network
  (mDNS); a firewall that actively refuses (RST, ICMP) instead of ignoring makes the call fail
  immediately. A network that does not relay multicast (guest Wi-Fi, client isolation) also
  prevents discovery. Outside the local network, the hub remains the meeting point.
- For these cases, the Arch package installs a ufw profile: `sudo ufw allow hlekkr` opens the
  port.

During a pairing, only the user of the payload knows the other side. It therefore announces
itself on the local network with the `DeviceID` of the creator (TXT record `pair=`), and the
creator, while a token is valid, calls it back (`CRYPTO.md` §5). The user of the payload calls
all the addresses of the creator at once, renews its announcement every 3 s, and also accepts an
incoming connection from the creator, for 30 s at most.

### Phones

A phone listens on its port while the app is running (open, or during a background sync), but
does not look for the other devices with the mDNS of the core: Android keeps port 5353 for its
own service, and the core cannot list the interfaces there. The app searches with `NsdManager`
and passes on what it finds. The core does, however, send its announcements itself
(`discovery.Announcer`), in the format above, from an arbitrary port and from each IPv4 address
that the app gives it (Linux then sends the packet through the interface that carries that
address); a device that is searching accepts them like the others. It does not answer queries.

- During a pairing, it announces itself with `pair=` as above: the creator behind a firewall
  calls it back.
- Afterwards, it only announces itself on a network where it has found a known device: as soon as
  it finds one, then every minute and at each sync while it is running. The computer then calls
  it, and the phone, which has no firewall, accepts. A new network (type or addresses) clears
  this finding. Announcing itself everywhere would reveal its `DeviceID`, which does not change,
  to every public network it passes through.
- Limits: IPv4 only (a link-local IPv6 address requires the interface, which Android does not
  give to the core); a phone frozen by Android (app in the background) no longer answers, and a
  computer that has seen it calls it in vain for 15 minutes at most.

## Version

Current version: **2** (`protocol.Version`), the only one accepted (`protocol.MinVersion`). Each
`Auth` announces a range `[protocol_min, protocol_max]`; the version retained is the smaller of
the two maximums. Disjoint ranges: each side closes and produces the `protocol-incompatible`
event, visible in the global state (`CRYPTO.md` §3).

Version 2 adds shared problems (`ProblemReport`, `DismissProblems`). Version 1 is no longer
accepted: it already no longer got past the preamble (`DECISIONS.md` D37, D38).

## Session opening

```
client                                    server
  ── TLS 1.3 (X25519MLKEM768) ──────────────▶
  ── Auth (client) ─────────────────────────▶  verifies identity, known device?
                                               otherwise: close, nothing else sent
  ◀──────────────────────────── Auth (server)
  verifies: server = called device
  ── ClusterConfig ─────────────────────────▶
  ◀─────────────────────────── ClusterConfig
  ── IndexUpdate… ──────────────────────────▶
  ◀──────────────────────────── IndexUpdate…
  ◀──── BlockRequest / BlockResponse ──────▶   (both directions)
```

Total timeout for the TLS handshake and the `Auth` exchange: 20 s.

If two devices call each other at the same time and obtain two connections (two connections in
opposite directions, that is with different TLS clients, registered less than 10 s apart), each
keeps the one whose TLS client has the smaller `DeviceID` (bytewise order) and closes the other
with the reason `duplicate connection`. Both sides apply the same rule without coordinating: they
agree on the TLS client of each connection, even one opened from both sides at once.

In all other cases, a new authenticated connection replaces the session already open with the
same device (closed with the same reason): if it calls, it is because it no longer has that
session. This is the case of a phone that changes network: its end of the old connection
disappeared with the interface, and no close reached the other side, which would have kept it
until its inactivity timeout.

A session that ends less than 2 s after it opened (refused by the peer right after the
handshake) does not trigger an immediate call back: the call back waits for the reconnection
delay, which doubles each time (up to `DialBackoffMax`, 1 min) and returns to 1 s after a longer
session. The threshold is short so that a peer that restarts a few seconds after connecting is
called back without waiting.

When a session opens, each folder that the peer shares restarts reception: items already known
but left without a source (the peer had left in the middle of a transfer) are requested
immediately, without waiting for the next attempt.

## Group configuration: `ClusterConfig`

Sent when the session opens, then at each local change (folder added, removed, device list
modified). For each folder that the sender shares with the recipient:

- `index_id`: random identifier of the local index of the sender. It changes if the index is
  recreated; the recipient then forgets everything it had received from the sender for this
  folder.
- `peer_index_id`, `peer_max_sequence`: what the sender has already received from the recipient
  (index identifier and highest sequence number). The recipient resumes sending its index from
  there; if `peer_index_id` does not match its index, it resends everything.

A folder offered by a peer but absent locally produces the `folder-offered` event. If the folder
is added later during the same session, the last `ClusterConfig` of the peer is replayed to start
the index exchange. A `ClusterConfig` that no longer lists a folder withdraws the offer of this
peer (D45): another connected trusted peer that still lists it takes it over, otherwise the offer
disappears. A device removed from the group likewise withdraws its offers.

A folder that the network policy of the sender forbids (`wifi-only` folder of a phone on mobile
data) is absent from its `ClusterConfig` for as long as that network lasts: the recipient stops
sending and requesting for this folder, keeps what it has received of it, and no longer counts
the sender among the sources nor among the present devices (no `stalled` problem). Back on a
permitted network, the sender sends a new `ClusterConfig`, replays the last one received and
resumes sending its index where it had stopped. None of this is a new message: a peer of an
earlier version sees a folder removed then put back.

`max_file_size` (non-zero): the sender, a phone on mobile data, for now only exchanges the files
up to this size in this folder (`docs/DECISIONS.md` D32). The recipient does not request from it
the blocks of larger files, counts it as absent for them (they wait without being a blocker nor a
`stalled` problem) and requests them as soon as a `ClusterConfig` raises or removes the limit. A
plaintext block of a larger file, requested anyway, receives `BLOCK_BUSY`. A peer of an earlier
version ignores the field: the phone then refuses those blocks and the file stays pending on that
peer.

Each folder carries `keys` and `key_generation`: all the generations of its key, sent only to
trusted devices and accepted only from them (`docs/CRYPTO.md` §6.1). The `ClusterConfig` also
carries `statements`: the known announcements and revocations, at most 1,000, every revocation
first (`docs/CRYPTO.md` §4).

`addresses` and `hub`: what the sender says about itself, that is its public address
(`public_address`, empty otherwise) and whether it is a hub. The recipient keeps at most 8 valid,
non-local addresses per device, in its state (not in its configuration), and tries them last
(`SPEC.md` §6); it copies `hub` into its configuration. A session is authenticated: a device thus
only speaks for itself. Local addresses are not announced here: local discovery finds them.

## Pairing: `PairRequest`, `PairResponse`

A session opened by an unknown device is accepted only while a pairing token is valid, and can
carry only one `PairRequest`, of 2 MiB at most, sent within 5 s; the exchange ends within 20 s.
`pair` direction: the request carries the token; the response, the trust granted to the new
device and the statements of the group. `join` direction: the adopting member sends the token of
the new device, the trust it grants to it and the statements of the group; the response
confirms. A wrong, expired or already used token closes the connection without a response
(`pairing-refused` event on the creator of the token). An already known device that sends a
`PairRequest` receives the usual `ClusterConfig`, which it reads as "déjà appairé" (already
paired). Details: `docs/CRYPTO.md` §5.

## Group: `DeviceAnnounce`, `DeviceRevoke`

An accepted (new) statement is relayed to all connected peers except the one that sent it. An
already known statement is not relayed, which stops the propagation.

## Index: `IndexUpdate`

One `FileInfo` entry per name (NFC relative path, `/` separator), with its version vector, its
local sequence number on the sender and the list of the SHA-256 hashes of its 1 MiB blocks.
Entries are sent in increasing sequence order, in batches of at most 1,000 entries and 4 MiB; a
file entry costs about 40 bytes per MiB of data, which limits a single file to about 400 GiB in a
16 MiB frame.

An entry also lists what it was made from: `ancestors`, the digests of earlier contents of the
file (`engine.ContentDigest`: SHA-256 over the type, the size and the block hashes, or the target
of a link), the content the changes began with first, then the latest ones, 16 at most. A device
that changes a file adds what the file held before; a device that applies an entry keeps its
list. A device that does not know the field relays it unchanged.

A received entry is checked (`engine.ValidateRemote`): valid name outside the reserved directory,
a version vector sorted by strictly increasing id with non-zero values, size consistent with the
blocks, 32-byte hashes, at most 64 ancestors of 32 bytes. An invalid entry is rejected with the
`remote-entry-rejected` event; it does not interrupt the session.
`invalid = true` marks a local modification of a receive-only folder: it is never applied by the
others.

Decision and conflict rules: `SPEC.md` §8, `docs/DECISIONS.md` D8 (equal versions, different
contents) and D62 (a version made from the content of another replaces it without a conflict
copy, whatever the vectors say).

## Blocks: `BlockRequest`, `BlockResponse`

A request designates a block by folder, name, offset, size and expected hash. The response
carries the same `id` (correlation chosen by the requester, unique within the session) and either
the data or a code:

| Code | Meaning |
|---|---|
| `BLOCK_NOT_FOUND` | the file has changed or the block no longer matches the hash |
| `BLOCK_NOT_SHARED` | folder unknown or not shared with the requester |
| `BLOCK_INTERNAL` | local error |
| `BLOCK_BUSY` | more than 64 requests in progress for this peer, or file beyond the size limit of the sender (`max_file_size`): retry later or elsewhere |

The server rereads the block from disk and checks its hash before sending it; the requester
checks it again on reception. A wrong block received from a peer is a visible error, never
written.

The reader of a session never blocks: requests are served in separate threads, and the "busy"
reply is immediate. Ordered messages (`ClusterConfig`, `IndexUpdate`) are processed in the order
they are received.

## Problems: `ProblemReport`, `DismissProblems`

Version 2. Each device makes the list of its problems known, so that a device without a screen
can be monitored from the others (`DECISIONS.md` D38).

- `ProblemReport{device, generated, problems, contacts}`: the list of the problems of `device`,
  dated by its clock (Unix nanoseconds). Sent only to connected trusted devices: when the session
  opens (its own list, then those it keeps of the others, except the recipient's), then at each
  change, and again when the last one is an hour old (its date says the device was there).
- `Contact{device, last}` (D64): when `device` of the report last was in contact with `device` of
  the contact, in Unix nanoseconds of its clock; `last = 0` if connected when the list was made.
  At most 256. Kept only from a trusted `device`, about a device known to the recipient other than
  itself, with `last` brought back to `generated`, then to the recipient's time, when later. A
  relayed list carries the contacts kept, with their dates. An older version ignores the field.
- Reception: ignored if `device` is the recipient or a device unknown to it, if the sender is
  untrusted and `device` is not the sender itself, if `generated` is more than five minutes ahead
  of the recipient's clock, or if it is not more recent than the last one kept for `device`. A
  smaller future date is brought back to the reception time; storage and relay use that bounded
  date. Otherwise the report replaces the previous one and is relayed to the connected trusted
  devices, except the sender and `device`.
- `Problem{level, kind, folder, device, name, message, since, dismissable}`: `level` is
  `warning` or `error` (any other value: `warning`); `kind` matches `[a-z][a-z0-9-]{0,63}` and
  `device` is empty or a `DeviceID`, otherwise the problem is discarded. At most 200 problems per
  list; `message` is truncated at 1 KiB, `name` at 4 KiB, `folder` limited to 256 bytes.
- `DismissProblems{kind, folder, device, target}`: asks `target` to clear its warnings of this
  kind (and of this folder, of this device when they are not empty). Accepted from a trusted
  device only. A device that is not `target` forwards it to `target` if it is connected to it,
  without going any further.

## Keepalive and closing

- `Ping` when nothing has been sent for 45 s; the session is closed if nothing is received for
  6 min 30 s (four missed pings).
- `Close{reason}` precedes a deliberate close; the reason is logged and published in the
  `device-disconnected` event.
- Reconnection by the caller with exponential backoff from 1 s to 1 min, to within ±20%.

## Untrusted node: `SealedIndexUpdate`, `VaultPurge`, encrypted blocks

A folder shared between a trusted device and an untrusted node goes through a **sealed** link
(`docs/CRYPTO.md` §6); between two untrusted nodes, nothing goes through.

- `ClusterConfig` to a node: no label, no device list, no keys; `index_id` is derived from the
  index of the sender and its current key (`docs/DECISIONS.md` D22). From the node to a trusted
  device: `retired_keys`, the keys it has refused since a purge. In both directions, `resend`
  asks the recipient to resend its whole index for this folder.
- `recovery`: the public records of the recovery sheets (16 at most), accepted only from a
  trusted device.
- `SealedIndexUpdate { folder, index_id, entries }` replaces `IndexUpdate`: each entry is an
  envelope in plaintext for the node (file identifier, version, deletion, identifiers and sizes
  of the encrypted blocks, key) and the complete sealed entry. Same batches as `IndexUpdate`. A
  trusted device opens each entry and discards it if a check fails (`vault-tampered` event,
  error-level warning); an entry sealed with a key it does not have is counted as unreadable,
  nothing more.
- `BlockRequest.encrypted = true`: the block is designated by its encrypted identifier (SHA-256
  of the encrypted block) and its encrypted size. A node reads it from its store; a trusted
  device encrypts it from its plaintext copy. The requester checks the identifier, then, if it is
  trusted, the decryption and the plaintext hash.
- `VaultPurge { folder, generation, key_id }`: from a trusted device to the node, when the
  conditions of `docs/CRYPTO.md` §6.6 are met.
- `Auth.recovery_proof`: proof of a recovery sheet, presented by a device that is restoring
  (`docs/CRYPTO.md` §6.7). A node that holds a vault examines it for an unknown client; it is
  ignored everywhere else.

These messages, received for a folder that is not shared in this way with the sender, are
ignored. A `PairRequest` outside a pairing session is ignored.
