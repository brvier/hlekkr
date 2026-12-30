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
   authentication the limit is 16 KiB. A `Message` with no known body, or with several, is a
   protocol error. An empty element of a list takes two bytes in a frame and a hundred times that
   in memory: the elements of a message (nested messages and strings of a list, at every depth) are
   counted before it is decoded, and more than any device sends, 500,000, are refused. A message
   that cannot be built (a text that is not UTF-8, more than a frame) is not sent, and the session
   goes on.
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

A phone listens on its port while the app is running (open, or during a background sync), or on
another one if it is taken (a second copy of the app, in a work profile), but does not look for
the other devices with the mDNS of the core: Android keeps port 5353 for its own service, and
the core cannot list the interfaces there. The app searches with `NsdManager` and passes on what
it finds. The core does, however, send its announcements itself (`discovery.Announcer`), in the
format above, from an arbitrary port and from each IPv4 address that the app gives it (Linux
then sends the packet through the interface that carries that address); a device that is
searching accepts them like the others. It does not answer queries.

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

Total timeout for the TLS handshake and the `Auth` exchange: 20 s for the device that calls, 10 s
for the one that is called. Each side reads as soon as the session is open, and sends its
`ClusterConfig` before any other message.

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
modified). The recipient goes by the last one it reads: they are built and sent one after the
other, and what changes while one is on its way goes in the next. A recipient that no longer reads
holds up nothing else. `statements` are applied before anything else is taken from the message: a
device they revoke must not be given the folder keys that come with them.

For each folder that the sender shares with the recipient:

- `id`: letters, digits, `.`, `_` and `-`, 64 characters at most, the first one a letter or a
  digit. Any other folder is ignored, and so are those after the 10,000th. `label`, like
  `device_name`, is only text to show: cut to 256 bytes, without control characters.
- `index_id`: random identifier of the local index of the sender. It changes if the index is
  recreated, or went back in time (below); the recipient then forgets everything it had received
  from the sender for this folder. No `IndexUpdate` goes before the `ClusterConfig` that gives its
  `index_id`.
- `peer_index_id`, `peer_max_sequence`: what the sender has already received from the recipient
  (index identifier and highest sequence number). The recipient resumes sending its index from
  there; if `peer_index_id` does not match its index, it resends everything.
- `max_sequence`: the highest sequence number of the entries the sender will send for this folder.
  The recipient has the whole index once it received everything up to it; before that, what it
  knows of the sender is incomplete, and it applies no deletion. It no longer waits once nothing of
  that index came for 10 minutes: a sender may announce more than it sends. Absent from a device of
  version 0.14.4 or before, and from what a trusted device says to an untrusted node, which decides
  nothing.
- `resend`: the index has to be sent again, from `peer_max_sequence`: the sender missed a batch, or
  its folder was away for a time (restarted by a change of its settings, held by the network policy)
  and what came meanwhile was ignored. Without it, the numbers of a `ClusterConfig` received during
  the session change nothing: the sending goes on from where it is.

The index of a folder is sent once both sides listed it, in whichever order: a folder added during
the session starts with the `ClusterConfig` that its addition sends, from what the last one of the
peer said. A folder offered by a peer but absent locally produces the `folder-offered` event. A
`ClusterConfig` that no longer lists a folder withdraws the offer of this peer (D45): another
connected trusted peer that still lists it takes it over, otherwise the offer disappears. A device
removed from the group likewise withdraws its offers. A folder removed here, that a connected
trusted peer still lists, is offered again, without an event.

A folder that the network policy of the sender forbids (`wifi-only` folder of a phone on mobile
data) is absent from its `ClusterConfig` for as long as that network lasts: the recipient stops
sending and requesting for this folder, keeps what it has received of it, and no longer counts
the sender among the sources nor among the present devices (no `stalled` problem). Back on a
permitted network, the sender lists it again in a new `ClusterConfig`, with `resend`, and goes on
sending its index. None of this is a new message: a peer of an earlier version sees a folder
removed then put back.

`shared`: the IDs of all the folders that the sender shares with the recipient, those left out of
`folders` for now included (forbidden by its network policy, or that it cannot open). A folder that
the recipient shares with the sender and that is not there:

- is shared on one side only: nothing of it is exchanged, and nothing fails. Both sides say so
  (`share-one-sided`), by what the other one said last, also while it is away: this one, and the one
  that is offered a folder it has without sharing it with the sender;
- is taken for one that the sender does not have, or no longer: whatever it announced of it before,
  the recipient does not count its copies any more (`docs/API.md`), since the files may be deleted
  there without a word. This is kept in the index of the folder. An untrusted node that said so is
  shown even after a restart: it may refuse this device from now on.

A device of version 0.14.4 or before does not send this list. A folder that it no longer lists, even
for its network, counts as stopped until it lists it again. That it is shared on one side only is
then said by the device that is offered it, and of an untrusted node, whose vaults wait for no
network.

`max_file_size` (non-zero): the sender, a phone on mobile data, for now only exchanges the files
up to this size in this folder (`docs/DECISIONS.md` D32). The recipient does not request from it
the blocks of larger files, counts it as absent for them (they wait without being a blocker nor a
`stalled` problem) and requests them as soon as a `ClusterConfig` raises or removes the limit. A
plaintext block of a larger file, requested anyway, receives `BLOCK_BUSY`. A peer of an earlier
version ignores the field: the phone then refuses those blocks and the file stays pending on that
peer.

Each folder carries `keys` and `key_generation`: its keys, the 500 most recent at most, sent only to
trusted devices and accepted only from them (`docs/CRYPTO.md` §6.1). The `ClusterConfig` also
carries `statements`: the known announcements and revocations, at most 1,000, the revoked devices
and the members sharing the room (`docs/CRYPTO.md` §4).

`addresses` and `hub`: what the sender says about itself, that is its public address
(`public_address`, empty otherwise) and whether it is a hub. The recipient keeps at most 8 valid,
non-local addresses per device, in its state (not in its configuration), and tries them last
(`SPEC.md` §6); it copies `hub` into its configuration. A session is authenticated: a device thus
only speaks for itself. Local addresses are not announced here: local discovery finds them.

## Pairing: `PairRequest`, `PairResponse`

A session opened by an unknown or revoked device is accepted only while a pairing token is valid,
and can carry only one `PairRequest`, of 64 KiB at most (2 MiB while a `join` token is valid) and
40,000 elements, sent within 5 s; any other message closes the connection without being decoded.
The exchange ends within 20 s.
`pair` direction: the request carries the token; the response, the trust granted to the new device
and the statements of the group. `join` direction: the adopting member sends the token of the new
device, the trust it grants to it and the statements of the group; the response confirms. A new
device that a group removed once puts the statements about itself in `statements`, in its `pair`
request or its `join` response (32 KiB at most): the other one may not have heard of them. Up to
version 0.14.4 they are neither sent nor read.
A wrong, expired or already used token gets a response without `accepted` (`pairing-refused` event
on the creator of the token), and so does a pairing refused for another reason: `trust` is then the
level the creator holds the device at, or `statements` the description of the group that removed
the creator, when that is what prevents it. Either way the connection is closed after the response.
Up to version 0.14.4 a wrong token closes the connection without a response. A connection that ends
without one may also have been lost, or crossed another one: the request is made again over the
next one, four times in all, before it counts as refused.

A device the creator already knows sends its `PairRequest` in their session, or as the first
message of a new one, where the usual `ClusterConfig` comes first. The `PairResponse` arrives among
the other messages, without `accepted` for a wrong token, and the session goes on. Up to version
0.14.4 the request is ignored there: whoever sent it goes on without an answer after 5 s, each side
knowing the other. Details: `docs/CRYPTO.md` §5.

## Group: `DeviceAnnounce`, `DeviceRevoke`

An accepted (new) statement is relayed to all connected peers except the one that sent it. An
already known statement is not relayed, which stops the propagation.

The reader of a session only has the registry decide on the statements it receives (`docs/CRYPTO.md`
§4): from then on a device that is revoked, or taken back with another trust level, gets nothing
more, not even what the rest of the same message brings, such as a renewed folder key.
Configuration, folders, relays and the statements this device signs in turn follow in another task,
one change at a time: they may wait for a folder to stop, which may itself wait for blocks from that
session.

A device that is revoked is sent the `DeviceRevoke` that says so, as the last messages of its
session, which is closed 5 s later at most. Nothing it sends is processed any more, and its block
requests get `BLOCK_NOT_SHARED`. One that was not connected would only find its connections
refused: when it calls, it is let in to be sent these messages and a `Close`, once a day at most by
each device. Nothing else goes through that connection, and what the revoked device sends there is
not read as messages. While a pairing token is valid, it is told in the same way when it sends
something else than a `PairRequest`. No statement names a device that an untrusted node only knew
through a recovery sheet, and removed (`docs/CRYPTO.md` §6.7): it is sent a `ClusterConfig` without
any folder instead, and is let in until it has read it once.

## Index: `IndexUpdate`

One `FileInfo` entry per name (NFC relative path, `/` separator), with its version vector (one
counter per device and index that changed the file, `docs/CRYPTO.md` §1), its local sequence number
on the sender and the list of the SHA-256 hashes of its 1 MiB blocks.
Entries are sent in increasing sequence order, in batches of at most 1,000 entries and 1 MiB (4 MiB
up to version 0.14.4); an entry larger than that travels alone.

A sequence number is never given to two entries of the same index, even by a database that went back
in time (a backup put back, a power cut that takes away writes thought to be on the disk): the peers
that already have the number would never receive the second one. The first entry written after the
index is opened therefore gets the clock of the device, in microseconds, or the number after the
last one when that is higher; the next ones follow. The numbers left out in between are recorded in
the index.

An index that went back shows when a peer connects: its `peer_max_sequence` is beyond the last
number of the index, or among those left out. The index then gets a new `index_id`, and every peer
receives all of it again; at most once each time the folder is opened, whatever the peers say. What
the device changed since is not made from the changes it forgot, and must not pass for it: the
versions of these entries move to the counter of the new index (`docs/CRYPTO.md` §1), so that they
are concurrent with what was forgotten, and both contents are kept.

An entry has to fit in a frame, which bounds the size of a file. It costs 40 bytes per MiB of data
between trusted devices, hence about 400 GiB, and 114 bytes per MiB once sealed for an untrusted
node (`docs/CRYPTO.md` §6.4), hence about 140 GiB. The entry of a larger file is not sent: the file
is reported in error on the device that has it (`file-error`), and the others go through.

`prev_sequence`: the number of the last entry sent before this batch (`peer_max_sequence` at first).
A recipient that did not get that far missed a batch: it keeps the entries of this one but not
its number, and asks for the rest again (`resend`), from the last number up to which it missed
nothing. Without the field (version 0.14.4 or before), only the batches that it ignored itself,
because the folder was away, are known to be missing. An entry sent again never replaces a later one
of the same name.

An entry also lists what it was made from: `ancestors`, the digests of earlier contents of the
file (`engine.ContentDigest`: SHA-256 over the type, the size and the block hashes, or the target
of a link), the content the changes began with first, then the latest ones, 16 at most. A device
that changes a file adds what the file held before, even when the list has it already: a content
the file came back to is told from the one it had left by the way that leads to it (versions up to
0.14.4 list each content once). A device that applies an entry keeps its list. When it merges
concurrent entries that hold the same, and one came back to that content, the merged entry has the
list of that one, the longest if there are several. A device that does not know the field relays it
unchanged.

A received entry is checked (`engine.ValidateRemote`): valid name outside the reserved directory,
a version vector sorted by strictly increasing id with non-zero values, 10,000 counters at most,
size consistent with the blocks, 32-byte hashes, at most 64 ancestors of 32 bytes. An invalid entry
is rejected with the `remote-entry-rejected` event; it does not interrupt the session.
`invalid = true` marks an entry that is not for the others: a local modification of a receive-only
folder, or a file that the device excludes since it announced it. They never apply it, and do not
count on the device for this file. An excluded file that is not there any more has no version left:
the device knows nothing of it.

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
| `BLOCK_NOT_SHARED` | folder unknown, not shared with the requester, or not open now (its disk does not answer) |
| `BLOCK_INTERNAL` | local error |
| `BLOCK_BUSY` | more than 64 requests in progress for this peer, or file beyond the size limit of the sender (`max_file_size`): retry later or elsewhere |

The server rereads the block from disk and checks its hash before sending it; the requester
checks it again on reception. A wrong block received from a peer is a visible error, never
written.

A request is not bounded in time while the connection carries something: on a slow link, several
blocks asked at once come one after the other. It is given up, and another device asked, once the
connection carried nothing but pings for 2 min, or after 256 MiB that did not bring the answer.

The reader of a session never blocks: requests are served in separate threads, and those beyond
the 64th are answered "busy" by one more, in turn. A peer that lets more than 4,096 of these
answers wait does not read them: its session is closed. Ordered messages (`ClusterConfig`,
`IndexUpdate`) are processed in the order they are received; once a session is closed, nothing it
had received is processed any more.

## Problems: `ProblemReport`, `DismissProblems`

Version 2. Each device makes the list of its problems known, so that a device without a screen
can be monitored from the others (`DECISIONS.md` D38).

- `ProblemReport{device, generated, problems, contacts, clock}`: the list of the problems of
  `device`, dated by its clock (Unix nanoseconds), or just after its previous list when the clock
  was set back. Sent only to connected trusted devices: when the session opens (its own list, then
  those it keeps of the others, except the recipient's), then at each change, and again when the
  last one is an hour old (its date says the device was there) or its clock was set back.
- `clock`: the clock of `device` when it sends the list itself; absent from a relayed one, and from
  a version up to 0.14.4. One that is more than five minutes ahead of the recipient's is a
  `clock-skew` problem there. A device whose clock is late thus names the others, which learn it
  from its list.
- `Contact{device, last}` (D64): when `device` of the report last was in contact with `device` of
  the contact, in Unix nanoseconds of its clock; `last = 0` if connected when the list was made.
  At most 256. Kept only from a trusted `device`, about a device known to the recipient other than
  itself, with `last` brought back to `generated`, then to the recipient's time, when later. A
  relayed list carries the contacts kept, with their dates. An older version ignores the field.
- Reception: ignored by an untrusted node, if `device` is the recipient or a device unknown to it,
  if the sender is untrusted and `device` is not the sender itself, or if it is not more recent
  than the last one kept for `device`. A future date is first brought back to the reception time;
  storage and relay use that date. A list that `device` sends itself also replaces an equally or
  more recent one when it says something else: a session keeps its messages in order, and the clock
  of `device` may have been set back. It is then dated just after the one it replaces, so that the
  devices it is relayed to follow. (A version up to 0.14.4 keeps a future date, and only takes a
  later one.)
- Relay: to the connected trusted devices, except the sender and `device`. However many lists a
  device sends, its latest one is stored and relayed once every 10 s at most. Each recipient has
  one message on its way at a time, and gets the latest list of a device when its turn comes.
- `Problem{level, kind, folder, device, name, message, since, dismissable, more}`: `level` is
  `warning` or `error` (any other value: `warning`); `kind` matches `[a-z][a-z0-9-]{0,63}` and
  `device` is empty or a `DeviceID`, otherwise the problem is discarded. At most 200 problems per
  list; `message` is truncated at 1 KiB, `name` at 4 KiB, `folder` limited to 256 bytes. From an
  untrusted node, 50 problems, and 256 bytes for `message` and `name`: trusted devices relay what it
  sends. The last problem, `problems-truncated`, counts those that were left out, in `message` and
  in `more`. A sender may also sum up the problems of one kind in one folder: `more` is then how
  many that one stands for, and counts for a million at most. The sender replaces what is not UTF-8
  in `name` and `message` (a file name may hold any byte) by U+FFFD: a string field holds nothing
  else, and one name would keep the whole list from being sent.
- `DismissProblems{kind, folder, device, target}`: asks `target` to clear its warnings of this
  kind (and of this folder, of this device when they are not empty). Accepted from a trusted
  device only, and not from one that an untrusted node knows through a recovery sheet alone
  (`CRYPTO.md` §6.7). A device that is not `target` forwards it to `target` if it is connected to
  it, without going any further; an untrusted node forwards nothing.

## Keepalive and closing

- `Ping` when nothing has been sent for 45 s; the session is closed if nothing is received for
  6 min 30 s (eight missed pings), or if the connection takes nothing more of what is sent for
  2 min. Both count from the last bytes, not from the start of a message: a large one takes the
  time the link needs. Up to version 0.14.4 they bound a whole message.
- `Close{reason}` precedes a deliberate close; the reason is logged and published in the
  `device-disconnected` event, cut to 512 bytes and without control characters.
- Reconnection by the caller with exponential backoff from 1 s to 1 min, to within ±20%.
- A device that wakes up cannot trust a session left open while it slept: the peer may have lost
  its power, or the network between them forgotten the connection, and nothing says so. It asks
  each connected device for a sign of life, a `BlockRequest` that names no folder: every version
  refuses it (`BLOCK_NOT_SHARED`), whereas a `Ping` has no answer. A session over which nothing
  arrives within 10 s is closed, and its device called again. A computer does so after a sleep of
  more than 30 s.
- A device that leaves a network ends the sessions that went through the address it had there, and
  calls every device again. A computer looks at its addresses every 10 s for that, and its other
  sessions go on; a phone hears of it from its system, and ends them all.

## Untrusted node: `SealedIndexUpdate`, `VaultPurge`, encrypted blocks

A folder shared between a trusted device and an untrusted node goes through a **sealed** link
(`docs/CRYPTO.md` §6); between two untrusted nodes, nothing goes through.

- `ClusterConfig` to a node: no label, no device list, no keys; `index_id` is derived from the
  index of the sender and its current key (`docs/DECISIONS.md` D22). From the node to a trusted
  device: `retired_keys`, the keys it has refused since a purge. The device forgets the entries that
  it last read under one of them: the node erased them.
- `type` tells what the sender has: `VAULT` for a node that keeps the folder encrypted, another type
  for a device that has the files. An untrusted node that gives another type has the folder in
  clear, and a trusted device that gives `VAULT` only has a vault: each was removed, then adopted
  again with another trust level. Nothing of the folder goes to it nor is waited for from it, and it
  does not count among the devices that keep the folder. It can tell too: a trusted device lists the
  devices of a folder to a trusted one only.
- `recovery`: the public records of the recovery sheets (16 at most), accepted only from a
  trusted device. Those that a node lists are the sheets it would accept: a trusted device notes it
  in `held_by`, a field that is never sent to an untrusted node, nor read in what it sends.
- `SealedIndexUpdate { folder, index_id, entries, withdrawn }` replaces `IndexUpdate`: each entry is
  an envelope in plaintext for the node (file identifier, version, deletion, identifiers and sizes
  of the encrypted blocks, key) and the complete sealed entry. Same batches and same
  `prev_sequence` as `IndexUpdate`; an entry the sender could not seal is not sent, and its number
  is never given as the previous one. `withdrawn`, from a trusted device only, gives the file
  identifier and the sequence number of each entry that is now `invalid`: the node stops waiting for
  what this device announced under that identifier, and keeps the entry it has. A node of version
  0.14.4 or before ignores the list, and goes on waiting. A trusted device opens each entry and
  discards it if a check fails (`vault-tampered` event, error-level warning); an entry sealed with a
  key it does not have is counted as unreadable, nothing more.
- `BlockRequest.encrypted = true`: the block is designated by its encrypted identifier (SHA-256
  of the encrypted block) and its encrypted size. A node reads it from its store; a trusted
  device encrypts it from its plaintext copy. The requester checks the identifier, then, if it is
  trusted, the decryption and the plaintext hash.
- `VaultPurge { folder, generation, keep_key_id, forget_key_ids, index_id, max_sequence }`: from a
  trusted device to the node, when the conditions of `docs/CRYPTO.md` §6.6 are met. Never sent to a
  node that does not announce `max_sequence`; a request that names no key to forget is refused.
- `Auth.recovery_proof`: proof of a recovery sheet, presented by a device that is restoring
  (`docs/CRYPTO.md` §6.7). A node that holds a vault examines it for an unknown client; it is
  ignored everywhere else.

These messages, received for a folder that is not shared in this way with the sender, are
ignored.
