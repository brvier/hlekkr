# Cryptographic construction

This document describes, **before implementation**, every assembly of primitives used by Hlekkr
(`SPEC.md` §0.3). Any change to the cryptographic code starts with a change to this document.
Unaudited project: this document says what is built, not that it is secure.

Primitives, all from the Go standard library (1.27):

| Use | Primitive | Package |
|---|---|---|
| Key exchange | X25519MLKEM768 (hybrid) | `crypto/tls` |
| Classical signature | Ed25519 | `crypto/ed25519` |
| Post-quantum signature | ML-DSA-65 (FIPS 204) | `crypto/mldsa` |
| Hashing | SHA-256 | `crypto/sha256` |
| MAC, PRF | HMAC-SHA-256 | `crypto/hmac` |
| Key derivation | HKDF-SHA-256 | `crypto/hkdf` |
| Authenticated encryption | AES-256-GCM | `crypto/aes`, `crypto/cipher` |
| Randomness | System CSPRNG | `crypto/rand` |

All the labels below are constants of `core/brand` or of the package concerned; they all contain
the `hlekkr-` prefix and a version number.

## 1. Device identity

- Two key pairs generated at first launch: Ed25519 and ML-DSA-65. Only the seeds (32 bytes each)
  are stored; the keys are recomputed on load.
- `DeviceID = SHA-256(pubEd25519 ‖ pubMLDSA65)` (32 + 1952 bytes hashed).
- Display: base32 (RFC 4648, uppercase, no padding) of the 32 bytes, i.e. 52 characters, in 13
  groups of 4 separated by `-`. Short form (logs, conflict names): the first 7 characters.
- Short identifier: the first 8 bytes of the `DeviceID` (big-endian unsigned integer). It names the
  author of a version (`modified_by`), to break a tie and to name a conflict copy.
- Counter identifier, in version vectors: the first 8 bytes (big-endian unsigned integer) of
  `SHA-256("version counter v1" ‖ 0x00 ‖ DeviceID ‖ index_id)`, where `index_id` names the local
  index that makes the version. A device that starts again from a new index does not know which
  versions of its own the others hold, so it must not count on from them (D75). Up to version
  0.14.4 it was the short identifier: such a counter stays in the vectors that have it. A collision
  only breaks the ordering of the versions of two indexes of the same folder, with negligible
  probability (2⁻⁶⁴ per pair).
- Key file `identity.key`: header `hlekkr-identity-v1\n`, then the two seeds. Linux: permissions
  `0600` in `$XDG_STATE_HOME/hlekkr/`. Android: the core goes through a secret storage interface
  implemented in Kotlin, which encrypts the file with AES-256-GCM under a non-exportable key of
  the Android Keystore.
- Android format (`KeystoreSecretStore`): an AES-256 key generated in the Keystore
  (`AndroidKeyStore`, alias `secrets-v1`, purpose encryption and decryption, GCM mode with no
  padding, random nonce enforced by the Keystore). One file per secret in the private directory
  excluded from backups (`noBackupFilesDir/secrets/<name>`): 12-byte nonce, then ciphertext and
  16-byte tag; associated data: the name of the secret (a renamed file does not decrypt). Written
  to a temporary file, `fsync`, then renamed. An empty secret deletes the file. Only this
  encryption at rest is done in Kotlin, with the system's primitives: all the cryptography of the
  protocol stays in the Go core.

### Dual signature

Single primitive used wherever the identity signs (§3, §4): for a context `ctx` (at most
255 bytes, the ML-DSA limit) and a message `m`:

```
DoubleSign(ctx, m) = ( Ed25519.Sign(key, ctx ‖ 0x00 ‖ m),
                       ML-DSA-65.Sign(key, m, context = ctx) )
```

Verification requires both signatures. The context provides domain separation between uses for
both algorithms: Ed25519 has no context parameter, so the context is prefixed to the message.
Implementation: `identity.SignDual`, `identity.VerifyDual`.

## 2. Transport

- TLS 1.3 only (`MinVersion = MaxVersion = TLS 1.3`), `CurvePreferences = [X25519MLKEM768]`.
  A peer that does not offer this group fails the handshake; there is no fallback.
  Verified by the `poc/tlspq` experiment (phase 0) and by the tests of `core/transport`.
- Each side presents a self-signed X.509 certificate carrying its Ed25519 identity key,
  regenerated at each start. `ClientAuth = RequireAnyClientCert`. The chain is not validated
  (`InsecureSkipVerify`): only the identity verification below counts, done before any
  application message. The certificate must carry an Ed25519 key, otherwise the connection is
  closed.
- The certificate has an empty subject and a random serial number: it names neither the software
  nor the device. A client that gets past the preamble (below) and offers the right group obtains
  the server's Ed25519 public key (as TLS 1.3 requires), not its `DeviceID` (which also depends on
  the ML-DSA key), nor its name, nor its version: the name is only exchanged after identity
  verification (§3).
- No ALPN and no project-specific extension: an arbitrary TLS client learns nothing, not even the
  handshake, since it does not know the preamble (`SPEC.md` phase 3).
- Before any handshake, each source address (IPv4 address, /64 prefix in IPv6) has a connection
  credit (10, replenished by one connection every 2 s) and at most 4 simultaneous handshakes; the
  server runs at most 128 at a time. Beyond that, the TCP connection is closed without a single
  byte sent.

### Preamble

Before TLS, each side of a TCP connection sends 32 bytes:

```
preamble(role, id) = nonce ‖ SHA-256("hlekkr-preamble-v1" ‖ 0x00 ‖ role ‖ 0x00 ‖ id ‖ nonce)[0:16]
nonce: 16 random bytes              role ∈ {"dial", "accept"}
```

- Whoever calls device `B` immediately sends `preamble("dial", DeviceID of B)`.
- Whoever accepts a connection first reads 32 bytes and checks the tag with its own `DeviceID`.
  If it is wrong, it closes without having sent anything. Otherwise it replies
  `preamble("accept", its own DeviceID)` and will be the TLS server; the caller, which checks
  this reply with the `DeviceID` it called, will be the client.
- Two devices that call each other at the same moment can end up with a single TCP connection,
  opened from both sides at once (`PROTOCOL.md`, firewall traversal). Each then receives a `dial`
  preamble carrying its own `DeviceID`; the TLS client is the one whose nonce is the larger
  (bytewise order). Equal nonces: close.

The preamble is not authenticated and does not need to be: it only chooses the TLS roles. An
intermediary that modifies it can only make the connection fail, which it can already do, or swap
the roles, which the `Auth` then signs together with the channel (§3). It contains no secret: the
`DeviceID` is not one, and whoever knows it can recognize a connection to that device. It
provides three things:

1. the TLS roles, which TCP no longer provides when both sides have called;
2. a client that knows neither the device's `DeviceID` nor a preamble meant for it (an Internet
   scan against the hub) gets nothing, not even the TLS handshake;
3. no constant string on the network: to anyone who does not know the `DeviceID`, the preamble
   is random.

The second point holds against a blind scan, not against someone who sees the traffic. A preamble
crosses the network in clear, and nothing makes it valid only once: sent again, to the same address
or to another one, it is answered by the device it was meant for and by no other. Whoever does so
recognizes this device there and reads its certificate, hence its Ed25519 key, which does not
change; not its `DeviceID`, its name or its version, nor any message (§3).

A device that answers at an address in place of the called device (stale address) closes
without replying: the call fails as it would to an unreachable address.

## 3. Session authentication

After the handshake, channel-bound value:

```
ekm = ExportKeyingMaterial("EXPORTER-hlekkr-auth-v1", nil, 32)
msg(role) = "hlekkr-auth-v1" ‖ 0x00 ‖ role ‖ 0x00 ‖ ekm        role ∈ {"client", "server"}
```

`Auth` message (first message from each side):

- accepted protocol versions (minimum, maximum);
- ML-DSA-65 public key;
- `DoubleSign("hlekkr-auth-v1-" ‖ role, msg(role))` (§1).

The role, present in the message and in the context, prevents reflecting a peer's own signature
back to it.

Order: the client sends `Auth` first. The server verifies it, then replies with its own `Auth`.
An unknown client (outside a pairing session) is therefore rejected without having learned the
server's ML-DSA key.

During the TLS handshake, as soon as it has the server's certificate and before it sends its
own, the client compares the Ed25519 key of that certificate with the key its registry (§4) holds
for the expected `DeviceID`, when it holds one, and aborts on a mismatch. A device that merely
answers at the address of a known device (false local announcement, stale address) therefore
learns nothing about the client: neither its certificate, hence its Ed25519 key, nor its `Auth`
(name, software version, ML-DSA key, restore proof, §6.7). Accepted leaks:

- on a first contact (pairing, device added by hand) the registry holds no key yet, and whoever
  answers with a valid preamble reads the client's certificate and its `Auth` before failing step
  2 below;
- an impostor that also knows the `DeviceID` of the caller, which a device announces on the local
  network, can answer as if both had called at the same moment, with a larger nonce (§2). It is
  then the TLS client, and the caller shows its certificate first, as any TLS 1.3 server does: the
  impostor reads its Ed25519 key. It reads nothing else, since the caller then sends its `Auth`
  only after verifying that of the device it called. TCP does not tell a connection opened from
  both sides from another one: refusing this answer would give up firewall traversal
  (`PROTOCOL.md`).

Protocol versions: the `[minimum, maximum]` ranges of both sides must overlap; the version used
is the smaller of the two maximums. The server replies with its `Auth` even if the ranges are
disjoint (the client is then already authenticated), so that each side can report
"version de protocole incompatible" (incompatible protocol version) with the peer's identity,
then closes.

Verification by the recipient:

1. Ed25519 key = key of the peer's TLS certificate;
2. `SHA-256(Ed25519 key ‖ received ML-DSA key)` = expected `DeviceID` (known device, or `DeviceID`
   from the QR code during a pairing);
3. both signatures are valid over `msg(peer role)`;
4. the device is not revoked (except on a connection that only carries a pairing, §5).

Any failure closes the connection without a detailed error message.

Hub self-test: a hub connects to its own public address and expects its own identity (expected
`DeviceID` = its own). The server accepts a client authenticated with its own identity and closes
immediately, without a session. Only the holder of the device's keys can pass this check: it
opens nothing to a third party.

## 4. Signed statements (announcement, revocation)

A statement is a protobuf message serialized once (`body`), carried with its signatures, and
never re-serialized before verification:

```
SignedStatement { body, sig_ed25519, sig_mldsa }
(sig_ed25519, sig_mldsa) = DoubleSign("hlekkr-statement-v1", body)       (§1)
```

`body` (`StatementBody`) contains: type (announcement, revocation), `DeviceID` of the issuer,
target device (`DeviceID` and, for an announcement, its two complete public keys), name, trust
level, `hub` option, addresses, issue date (Unix seconds from 1970 to 9999, issuer's clock), 16
random bytes, and two lists of hashes of revocations of the same target device, 64 each at most:

- `supersedes`: the recorded revocations an announcement overrides, or that a revocation takes
  over (below);
- `restates`: what the statement carries on from earlier ones. In an announcement, the
  revocations that were lifted before and that its issuer no longer holds. In a revocation that
  takes others over, the decisions it only repeats under another signature. A version up to
  0.14.4 ignores this list (field 13) and does not fill it: its takeovers repeat the revocations
  of their `supersedes`.

Maximum size of a `body`: 8 KiB; an announcement that would be larger leaves its last addresses
out. A statement is identified by its hash, `SHA-256(body)`, and it **names** the hashes of both
lists.

### Public key registry

Each device keeps the public keys (Ed25519, ML-DSA-65) of the devices it knows. A key enters the
registry only through one of these two paths:

- an authenticated session (§3): the keys were verified against the peer's `DeviceID`;
- an announcement that is correctly signed by an issuer that counts: `SHA-256(Ed25519 key ‖
  ML-DSA key)` of the announcement = target `DeviceID`.

The registry makes it possible to verify a statement issued by a device never met directly.

### Acceptance

A received statement (directly, in a `ClusterConfig` or in a pairing response) is accepted if and
only if:

1. `body` decodes and does not exceed the maximum size;
2. the issuer's keys are in the registry (the issuer may be the local device);
3. both signatures are valid;
4. the issuer is the recipient itself, or a device the recipient trusts and whose registry does
   not hold it revoked (one exception: devices that revoke each other, below). On an untrusted
   node, a device registered through a recovery sheet only (§6.7) is not an issuer;
5. for an announcement: the keys of the target device yield its `DeviceID` again;
6. for an announcement: its issue date is not more than 24 hours ahead of the recipient's clock.
   A revocation is accepted whatever its date: no date decides anything against it (below), and a
   device whose clock is late, such as a hub that starts without a battery-backed one, must not
   go on serving a device that was removed;
7. it is not superseded (below).

An issuer that is known but untrusted: the statement is ignored and produces a visible event and
`warning` state (`SPEC.md` §5). An unknown issuer: the statement is silently ignored; it will be
offered again by the next `ClusterConfig`, once the issuer is known. An announcement dated too
far ahead is ignored with a visible event. It is kept in memory, 200 at most, and judged again
soon after the local clock is set right: a small server that starts without a battery-backed clock
learns so that it is an untrusted node, and who is in the group.

A batch of statements is processed until a fixed point is reached, whatever its order, and its
effects are applied only then, from what the registry holds in the end: a device that the batch
both announces and revokes is never added, not even for the time of the batch, and one that it
revokes and announces again loses nothing. During the batch, a device that it announces counts as
an issuer with the trust level of that announcement when it was unknown, or when it comes back
from a revocation: the result does not depend on how the statements are grouped.

An issuer cannot fill the registry of the others: 256 revocations of strangers, and the
announcements of 500 devices, are kept for each issuer; further ones are refused. A stranger is a
device that the recipient does not know, that never connected to it and that nobody announced:
the revocation of any other device is always taken.

Effects:

- **announcement** of an unknown device: it is added with the name, the trust level, the `hub`
  option and the addresses of the announcement, and "introduced by" the issuer; visible event. An
  announcement never changes the trust level of an already known device: only an explicit pairing
  on the local device sets it (`SPEC.md` §14). One that gives another level is reported by a
  `warning`: two members would not send the same things to that device. A device that comes back
  from a revocation is not a known one: it left, and is added again. When its trust level is the
  same, it keeps its folders;
- **revocation**: the target device is removed from the configuration and from all folders, and its
  sessions are closed, after it was sent the revocation. One that was not connected gets it when it
  calls (`PROTOCOL.md`). A revocation that targets the local device is kept and reported, with no
  other local effect; the report goes away when an announcement lifts it;
- **announcement of the recipient itself**: recorded, with one effect only: a device announced as
  untrusted knows it is a node (§6) and issues no statement.

The registry is written first, then the effects are applied: they reopen folders and write the
configuration, which the reader of a session never waits for (`PROTOCOL.md`). A revocation takes
effect in memory at once, even when nothing can be written (full disk): the device is
disconnected and gets nothing more, and a problem is shown until the files are written. The same
holds for a device that comes back from a revocation with another trust level, until it is added
again. The folder keys to renew are those the device knew at that moment (§6.1). The
configuration follows the registry again at every start and after every batch: a device it holds
revoked is removed, and a device whose announcement was accepted but never applied is added. A
device that was applied once and that the user took out of the file by hand stays out. One that
came back with another trust level is noted in the state of the node until the configuration has
that level: stopped before, or unable to write that file, the node removes and adds it again at
the next start. Without such a note, a configuration that gives a device another trust level than
the registry does, such as an old file that was put back, stands as for an announcement above, and
the `warning` is shown at each start. The device then never describes that one to the others as
more than the registry does: holding as trusted a device that the recorded announcement calls
untrusted, it signs no announcement of it, and a newcomer learns it from another member. The other
way round it signs the level that it has, the lower of the two.

A device that the registry holds as a member and that is missing from the configuration, because
the file was lost for instance, comes back with the level of the recorded announcement when it is
declared by hand, or paired without a level: another one takes a pairing that gives it.

A registry file that cannot be read is set aside and reported, never replaced silently.

### Revocation and reintroduction

For each target device the registry keeps one announcement and, for each issuer, the latest
revocation ("latest": one that names the other, else issue date, then hash).

- A revocation signed because the user removes the device is a **decision** of its own: it names
  nothing. One that names others only **repeats** decisions made before it.
- An announcement **overrides** a revocation of its target that it names. It also overrides one
  that only repeats earlier decisions when it names all of those: a new signature adds nothing to
  a decision that was lifted. The registry does not keep such a revocation.
- A device is **revoked** as long as the recorded announcement does not override a recorded
  revocation.
- A revocation is accepted when it is later than the recorded revocation of the same issuer for
  the same target, and when the recorded announcement does not override it. No announcement,
  whatever its date, makes a new decision ineffective, and its own date depends on no
  announcement: an issuer dates it after its previous revocation of that target, nothing else.
- An announcement is accepted when it overrides every recorded revocation of its target. One that
  leaves a recorded revocation out is refused: it brings nobody back. It is still kept when no
  other is recorded for that device, because it tells that the device was trusted, on which the
  rule for devices that revoke each other depends (below). One whose `supersedes` names a
  revocation never seen here waits for it, like a statement from an unknown issuer: a device then
  always applies the revocation before the return. One that came in the same batch and was refused
  has been seen: nothing more would come.
- When an announcement of that target is already recorded and the target is not revoked, the one
  that names more revocations is kept, and the later one when they name the same: what was
  lifted once is not forgotten because a device that never heard of it describes the group. The
  recorded one also gives way when its issuer no longer counts.
- An issuer names the revocations it has recorded, and those the recorded announcement names,
  when it announces a device after an explicit pairing on that issuer. The announcements made to
  describe the group (§5) are never made for a revoked device.

The 16 random bytes of a revocation make its hash unpredictable: an announcement signed before a
revocation cannot name it. A trusted device that was compromised can therefore not prepare an
announcement, dated in the future, that would cancel its own later revocation, and replaying an
old announcement does not reintroduce a device. Only an announcement made **after** the
revocation was received, hence resulting from a new explicit pairing on a trusted device,
reintroduces it.

Dates decide nothing between a revocation and an announcement, and nothing about a revoked
device. They order the announcements of a device that is not revoked, and the revocations of one
issuer for one target. A date set as far ahead as point 6 allows can therefore neither keep a
revocation from being accepted nor keep a revoked device from being paired again; it only delays,
for a day at most, a later announcement of a device that is not revoked.

A device whose clock was wrong signs again, with the present date, its own statements dated more
than 24 hours ahead: others may have refused them. Such a revocation repeats the same decision.

### Statements of a device that no longer counts

A device stops being an issuer (point 4) when it is revoked, and when it is paired again as an
untrusted node. A device that joins the group later has no means to verify what it signed. What it
signed stays in effect where it is recorded, and the members that remain state again, under their
own signature, what must outlive it. The same goes for a device that merely left the
configuration: nothing it signed is ever deleted for that reason, or an older configuration file
would bring back the devices that were removed since.

- Its **revocations**. One that the announcement of its target names is deleted. One that is
  still in effect is **taken over**: a trusted device signs its own revocation of the same
  target, which names it (`supersedes`) and repeats its decision (`restates`); a device that
  records the new one deletes the old one. The device that revokes an issuer first takes over the
  revocations that issuer made, then signs the revocation of the issuer: a peer never holds the
  second without the first. That includes those a stolen device made before it was removed: the
  safe choice is that their targets stay out. The device that takes one over shows a warning
  (`revocation-kept`) for each target that nobody else had revoked, so that the user can pair it
  again. A revocation of a device that nobody ever announced is not taken over, and a revocation
  of the local device itself is deleted: the others take it over if they hold it.
- Its **announcements**. One stays recorded but gives way to any acceptable announcement of the
  same target that names as much, whatever the dates. Each trusted device announces again, under
  its own signature, every device it still knows and that is not revoked, when the recorded
  announcement of that device was issued by a device that no longer counts, or has in `supersedes`
  a revocation that is no longer recorded (a newcomer could never obtain it, and would wait for
  ever). This is not a reintroduction: the new announcement names what the previous one named,
  with what is no longer recorded in `restates`, and nothing else.

Apart from the short time before a takeover, a registry thus holds revocations of current
members only: a newcomer can verify every one of them, and a device revoked by a member that was
revoked later stays revoked for the newcomer as well. The number of revocations an announcement
has to name is bounded by the number of trusted members. Beyond 64 the pairing is refused: the
issuers that should not count are revoked first. Of the revocations lifted before, the 64 latest
are named.

An **untrusted node** signs nothing: it keeps the old revocation until one that names it arrives,
or until a trusted device describes a group where the issuer of that revocation no longer counts
and where its target is a member. The node then follows the group: the members have not heard of
that revocation, or do not count it. One that answers another (below) puts both devices out for the
members too: the node only gives it up when the device that sends the description cannot count it,
because it does not announce its issuer as trusted, or holds the revocation that it answers as
lifted. It does not record that revocation again until its issuer counts again, and never once it
has given it up three times: it would otherwise change sides each time it meets two members that
contradict each other. In the same way, the node drops an announcement whose issuer no longer
counts when a trusted device describes that issuer as out and the target as revoked: no member
accepted that pairing, made by a device that had been removed and did not know it yet. What the
node signed itself, when it was a trusted device, gives way like the rest: it would be the only one
to follow it, and would hear nothing from the member that it had revoked.

A trusted device that holds itself revoked signs nothing either, and follows the group in the same
way. It was told so by a device that the members may have removed since, or that one of them had
removed before: nobody would ever name that revocation, and the device would stay silent for good.

A device can only verify what leads back to a device it knows. A member that was away while the
issuer of some announcements was removed cannot verify those that the remaining members signed for
each other. Neither can an untrusted node that was off while the group grew: each pairing announces
the known devices again (§5), and the announcements that the device it knows holds in the end may
be the work of the others alone. The member that describes the group to it sees that: the
description it receives (the list of a `ClusterConfig`) holds neither those members nor, however
far one looks, a device that announced them; or it holds that device revoked, by a revocation that
the announcement known here does not name. It then announces them itself, once for a session at
most. It also announces the device it talks to, when that one describes itself as revoked and does
not count the member that brought it back. It does not sign what that device would refuse as well,
holding a revocation of the subject that this announcement would not name: every member would sign
one again at each session with it.

A device whose own revocation is lifted joins the group again: it learns every member from the
description, including those it had removed for itself alone while it was out.

### Devices that revoke each other

A device is stolen. The user removes it on another one, and the thief removes that one from the
stolen device. If the first revocation to arrive decided alone, the group would split, and the
stolen device would stay a member wherever it was heard first. The result must not depend on the
order:

- the revocation signed by a revoked device counts against the device that revoked it, and
  against no other. That device must have revoked it by its own decision (a revocation that takes
  others over gives no such right), and the answer must come from a device that was announced as
  trusted. Both devices are then **out**, and the members that hear the two revocations show a
  warning (`revocation-conflict`), until one of the two devices is paired again with a member. A
  pairing between the two settles nothing for the others: neither counts as an issuer;
- the members take both revocations over, as above: the conflict does not depend on the two
  devices any more.

A stolen device can thus neither stay in by revoking first the one that removes it, nor remove
another member once its own revocation is known.

In a longer ring (A revokes B, B revokes C, C revokes D, D revokes A) no revocation is an answer,
and what counts depends on the first one heard. When a member is shown a revocation whose issuer
is revoked here, against a device that counts here and that revoked others, it signs its own
revocation of those others, unless it has one. Those who heard the ring in another order do not
count that device, but they count the member: both sides end with the same devices out.

A device that knows it is revoked signs revocations only against those that revoked it. Removing
any other device there has a local effect only: signed, that removal would come into force the day
the device is paired again. An untrusted node refuses to remove a member: nobody would follow it. A
node that holds all its trusted devices revoked has to be paired again. A device that is removed,
then joins another group, leaves the former one (§5).

### A device that is not known here

Another member, or an untrusted node, may hold a device that this one never heard of: that is the
case of all the former devices after a restore (§6.7). A trusted member therefore revokes a device
it does not know, given its complete `DeviceID`, like any other one. It cannot tell which folder
keys that device had, and asks to renew those of every folder it has a key of (§6.6), unless the
registry announces the device as untrusted: such a one never had any.

A `DeviceID` carries no checksum. One copied with a mistake designates a device that does not exist:
its revocation harms nobody, and puts nobody out. The device that signs it cannot tell, and says so.
An untrusted node and a device that knows it is revoked sign nothing here either: the device is not
found there.

### Limits

- a pairing names only the revocations of the target that one of the two devices knows (§5). The
  devices that know another one keep the target revoked, and the device that paired removes it when
  that revocation reaches it; the pairing is then redone;
- a version up to 0.14.4 ignores `restates`: one that was away while a revocation was lifted, and
  its issuer removed, takes that revocation over when it comes back, and keeps the device out
  until it is paired again. The devices that know the list are not affected;
- a stolen device can have the device that removed it put out again as long as it reaches a
  member that has not heard of its own revocation yet;
- a removed device does not hear that the one that removed it was removed since, if it has taken
  the device that did so off its own list. It stays out, and says so, until it uses the payload of
  a member or a member adopts it: it then leaves its former group (§5). Its own payload, or
  adopting the member itself, does not bring it back;
- revoking a device does not revoke the devices it introduced. They remain members, recorded as
  introduced by it, and are revoked one by one if they are not recognised.

### Description of the group

Accepted statements are kept (for each target device: one announcement and the latest
revocation of each issuer) and relayed by all nodes, untrusted ones included: immediate sending
to connected peers (`DeviceAnnounce`, `DeviceRevoke`) and list in each `ClusterConfig`. That list
holds 1,000 statements at most. The statements about one device go together: an announcement is
never listed without the revocations of its target. When they do not all fit, the revoked devices
have half of the room, the latest first, then the members the other half, and what one of them
leaves goes to the other; revocations of devices that nobody announced come last. A flood of
announcements hides no revocation, and a flood of revocations hides no member. The registry file
holds them all.

A device may learn a revocation together with the announcement that lifts it. It does not pass
them on one by one: a device that knew of neither would follow the first one, and cut the session
that was to bring the second. It sends its list again instead, which is judged as a whole. A
version up to 0.14.4 passes them on one by one.

## 5. Pairing

### Tokens and payloads

- Token: 32 random bytes, single use, valid for 5 minutes, encoded in base32 in the payload. The
  creator of the token keeps only `SHA-256(token)`, the trust level and the folders to share, and
  compares in constant time. An attempt with a wrong token does not consume the token (256 bits
  cannot be guessed) but produces an event. The five minutes are counted by two clocks, and end
  with the first of the two: the monotonic one, which nobody can set back but which stops while
  the device sleeps, and the wall clock, which does not stop. During that time, the device that
  used the token may present it again, as long as it is still a member: it did not get the answer.
  It gets the same one, and nothing is granted a second time. Requests are dealt with one after the
  other: one that is made again before the first is done waits for its outcome.
- Two directions (`SPEC.md` §5):
  - `hlekkr://pair?id=…&token=…&addr=…&hub=…`: created by a member A, used by the new
    device B;
  - `hlekkr://join?id=…&token=…&addr=…`: created by the new device N, used by a member A
    ("adopt").
- `id` is the creator's `DeviceID`; `addr` its addresses; `hub` public addresses of hubs known to
  the creator, tried after `addr`. At most sixteen of each, the most useful first, and as many as
  2 KiB of payload hold: the last hubs are left out first.
- The device that shows a `pair` payload, and the one that adopts, vouch for the other in front of
  the group (§4). An **untrusted node** therefore does neither: it shows a `join` payload, and a
  member adopts it. A device that used a `pair` payload of a node would hold the node as trusted,
  and send it folder keys.
- The trust level and the folders belong to the member. The user of a `pair` payload has none to
  give: a level other than `trusted`, or a folder, given with one is refused, instead of being
  ignored while the creator of the payload becomes a trusted device.

### Pairing window

While a token is valid, the creator accepts an authenticated (§3) device that is unknown, or that
it holds revoked (§4), even if its configuration still lists it: as server when that device calls
it, or as client when the creator calls it back (below). Once the token is used, the window stays
open, for as long as the token would have been valid, to the device that used it and to no other.
Such a session is never an ordinary one: it can carry only one message, `PairRequest`, which must
arrive within 5 s, of 64 KiB at most, or 2 MiB while a `join` token is valid: only the request that
answers it describes a group. A wrong token gets a `PairResponse` without `accepted`, and no reason;
any other message or any failure closes the connection without detail. (A version up to 0.14.4
closes it for a wrong token as well.)
A client that presents a recovery proof (§6.7) does not come for a pairing: when its proof is
refused, so is the client, window or not. At most twenty such sessions wait for their request at a
time; when a further one arrives, the one that has waited longest is closed. A device that holds
the token sends its request at once: strangers who say nothing push each other out, not the
expected device. The group description of a `join` request (below) is cut to 512 KiB by the rule of
§4: half of the room for the revoked devices, the other half for the members, and what one of them
leaves goes to the other. The rest follows in the first `ClusterConfig`.
Accepted leak: during the window, any client learns the ML-DSA key and the name of the creator (its
`Auth`). Outside the window, an unknown client is rejected before the server sends anything (§3). A
device that the group removed, and that is let in to hear it, learns the same from each device that
it calls: it knows most of them since it was a member.

### Flow

In both directions, whoever uses the payload calls the creator with expected `DeviceID` = `id`
from the payload (§3, steps 1 to 3), and **sends the token only after** this verification. A
network intermediary can therefore neither obtain the token nor impersonate the creator.

`pair` direction (A creates, B uses):

1. B → A: `PairRequest { token, name, addresses, hub, statements }`. The statements are those about
   a removal of B, if any (below).
2. A checks the token, processes the statements about B (§4), records B with the trust level of the
   token, issues the signed announcement of B and replies `PairResponse { accepted, trust,
   statements, name, addresses, hub }`. The statements describe the group: its revocations and, for
   each device known to A, an announcement signed **by A**. B trusts A only at that point: an
   announcement by another member, which A may hold in its place, is one B could not verify. A
   therefore signs its own for each device whose keys it knows and whose recorded announcement is
   not A's.
3. B records A as a trusted device, brings it back if it holds A revoked (below), then processes
   the statements (§4).

`join` direction (N creates, A uses):

1. A knows the keys of N from the handshake; it signs the announcement of N with the trust level
   chosen on A, and its own announcement of every other device it knows (as above).
2. A → N: `PairRequest { token, name, addresses, hub, trust granted to N, statements }`.
3. N checks the token, records A as a trusted device, brings it back if it holds A revoked (below),
   processes the statements (§4) and replies `PairResponse { accepted, name, addresses, hub,
   statements }`. The statements are those about a removal of N, if any (below).
4. A processes the statements about N, records N with the chosen level and broadcasts its
   announcement.

The creator replies as soon as the other device is in its configuration and its registry; it then
shares the folders. A pairing the creator refuses for another reason than the token (trust level
below, configuration that cannot be written) leaves the token valid for the device it is meant
for. When the statements of the other device's group revoke that very device, by the signature of a
member that counts, the pairing fails: the revocation stands.

**A revoked device paired again.** Both devices may hold a revocation of the other. The member
announces the new device in any case, and its announcement names the revocations it holds (§4). The
new device does the same for the member if, and only if, it holds it revoked: it signs an
announcement of the member that names those revocations, before it processes the statements (those
of a revoked issuer do not count). Without it the registry would take the member out again at the
next start. A device that this pairing makes an untrusted node signs nothing: it deletes those
revocations from its registry.

Either of the two may not have heard yet that the other was removed: it was off. Its announcement
would name nothing, and the pairing would be undone as soon as the two describe the group to each
other. A device that was removed once therefore tells what is said of it: its revocations, and its
announcement, which may lift them. It does so in its request, in its response or in the description
of the group. When there is a revocation in it that the other one never heard of, that one
processes these statements first, those about that very device only, as any batch (§4), and signs
only then. A device up to version 0.14.4 neither tells them nor reads them: the pairing has to be
made twice.

**A removed device that joins another group.** A device that holds itself revoked, and joins the
group of a member, looks first at the group that this member describes. When the member names that
revocation, the device comes back; when it does not, but counts one of those that made it as a
member, it is the same group: the revocation stands, and that member is about to learn it.
Otherwise nobody there will ever name the revocation. The device then leaves its former group for
good, before it does anything else: it takes the devices that the new group does not have off its
list and out of its folders, deletes the statements of its registry, and only then reads the
description. Were it to keep them, it would vouch for them, and what they signed would count in the
new group, their revocation first. The notice `self-revoked` then says which devices nothing is
shared with any more, until the user dismisses it.

**A removed device brings nobody in.** A newcomer would believe that it joins the former group. A
device that holds itself revoked therefore adds no device that its group never had: it does not
adopt one, and refuses the one that uses its `pair` payload, with the description of the group in
the `PairResponse` all the same. The newcomer reads the revocation there and tells its user, who
can use the payload of another member, or adopt the removed device. It does the same when a removed
device accepts it, or adopts it, as an older version does: nothing is recorded of such a group. A
former member that uses the payload takes the removed device back, as above.

**Devices that already know each other.** A payload used between them is honoured, whichever of
the two forgot or restricted the other. The request goes over their session, or, without one, over
a connection where the creator, which sees an ordinary session, first sends its `ClusterConfig`:
the user of the payload waits for the `PairResponse` behind it. The creator uses up the token and
shares the folders. "Déjà appairé" (already paired) is told only when each side knew the other. A
device known through a recovery sheet only (§6.7) becomes an ordinary one. An older version does
not answer a `PairRequest` in a session: the user of the payload goes on without an answer after
5 s. A pairing never changes the trust level of a device that is known:

- granted `trusted`, known as untrusted: it stays untrusted, gets the folders sealed, and a
  warning says so on the member;
- granted `untrusted`, known as trusted: refused on both sides. That device holds the folder keys
  and the files; to treat it as a node, it is first removed, and the keys renewed (§6.6);
- the creator of a `pair` payload known as untrusted by its user: refused.

What is known is what the group says once the statements about a removal were heard (above): the
other device may have been removed, and paired again with another level, while this one was off.
A member that adopts it without giving a level then takes that one; one that gives another level is
refused, as above.

To change the level, the device is removed, then paired again.

**Connections that cross.** While a device uses a payload, the creator may call it as well: to get
through a firewall (below), or because it still knows this device and is looking for it. A creator
that knows the device keeps one connection of the two, by its own rule (`PROTOCOL.md`, "Session
opening"), and the user of the payload cannot tell which. It therefore closes none of them, and
gives up none that is being set up, before it has the answer. When the one it asked over ends
without an answer, it makes the same request over the next one, four times in all: the token is
still valid if the creator did not read the request, and gets the same answer if it did (above). A
creator that says nothing for 20 s has not refused: it may have done its part, and the user is told
to look at it.

Callback by the creator (firewall traversal, `PROTOCOL.md`): while it uses a payload, the device
announces it on the local network (mDNS, `pair=<DeviceID of the creator>`). The creator, while a
token is valid, calls back the device that announces it, expecting the announced `DeviceID`. The
resulting connection, whatever the TLS role of each side, follows the rules above: the user of
the payload verifies the identity of the creator before sending the token, and the creator
accepts only a `PairRequest`. The announcement only gives an address to call: a device that
announces it falsely obtains at most the `Auth` of the creator (the leak of the pairing window,
above) and nothing without the token. The creator calls back each device at most once every 5 s,
and at most four at a time.

The trust level granted to the new device is always set by the member (when creating the token in
the `pair` direction, when adopting in the `join` direction), never by the new device. After the
pairing, the connection is closed; ordinary sessions (§3) take over.

## 6. Untrusted nodes

Vocabulary: the **node** is the untrusted device, in `vault` mode; a **trusted device** is any
other member of the group. Implementation: `core/vault`.

### 6.1 Folder keys

- `K`: 32 random bytes. A key belongs to a generation `g` (integer, 1 when the folder is created)
  and is designated by its identifier `key_id` (16 bytes, see below).
- Derivations, with `info(label) = label ‖ 0x00 ‖ folder id ‖ 0x00 ‖ g (32-bit big-endian)`:

```
key_id  = HKDF-SHA-256(K, salt = "hlekkr-folder-v1", info("id"), 16 bytes)
K_names = HKDF-SHA-256(K, salt = "hlekkr-folder-v1", info("names"), 32 bytes)
K_meta  = HKDF-SHA-256(K, salt = "hlekkr-folder-v1", info("meta"), 32 bytes)
K_data  = HKDF-SHA-256(K, salt = "hlekkr-folder-v1", info("data"), 32 bytes)
```

- `key_id` is public (it appears in every envelope): HKDF being a pseudorandom function, it
  reveals nothing about `K`.
- `K` is transmitted only to trusted devices, in `ClusterConfig`, over an authenticated session
  (§3), together with the known keys of the folder, the 500 most recent at most. It is never
  transmitted to a node nor relayed by one. Reception: only from a trusted device (otherwise:
  ignored, visible event).
- Creation: when adding a folder that no peer offers. A folder accepted from an offer waits for
  the key from a trusted device. A folder may also be in the configuration without a key: written
  there by hand, or by a version up to 0.14.4 that failed to save the key. At startup it gets one
  if it is shared with no trusted device. Otherwise one of them may have its key, and the folder
  waits for it. As nothing is sent to a node without a key, a folder that a node should keep and
  that has none is a visible problem; a rotation (§6.6) makes one.
- **Several keys per generation** (D11, revised in phase 4). Two devices that create the same
  folder before exchanging their keys, or that rotate the key at the same time, produce two keys
  of the same generation. Each device keeps **all** the keys it receives: an entry sealed with any
  of them stays readable. The **current key**, the one used for sealing, is the key of the highest
  generation, then the smallest (bytewise order): as soon as they know the same keys, all devices
  choose the same one. An event reports two keys of the same generation.
- **Bounds.** A generation counts the rotations of a key, which are asked for by hand. A device
  that could give a key any generation would impose its own for good, even once it is revoked:
  nothing comes after 2³² - 1. The keys that a device sends are therefore taken from the lowest
  generation to the highest, 500 new ones per message at most, and one that is more than 1000
  above the highest known by then is refused (visible event). Reaching the last generation would
  take millions of keys. A rotation that finds none left fails, and says so.
- Storage: `folder-keys` secret (§1: `0600` file on Linux, Keystore on Android). A key seals,
  opens and travels only once it is stored: one that is only in memory is lost at the next start,
  with what it sealed. A key that cannot be stored is therefore not created, or, when another
  device sent it, left aside with a visible problem and stored later.
- **Removed folder.** Its keys stay: added again, the folder has the same ones, and they may be the
  only ones that open what a node keeps. When a recovery sheet (§6.7) then brings a folder of the
  same identifier and none of these keys is on the sheet, they are those of another folder, or of a
  sheet copied with a mistake. The device goes on with the keys of the sheet alone. Next to them,
  one of the others could come first in the order above: everything would be sealed again with it,
  and the node asked to forget the keys of the sheet (§6.6), the only ones that are on paper. They
  are not deleted: they stay in the same secret, **unused**, where they seal nothing, open nothing
  and are sent to no one. With one key in common, it is the same folder, and its keys are put
  together. A version up to 0.14.4 does not know of unused keys, and drops them when it writes the
  secret.

### 6.2 Opaque file identifier

`id = HMAC-SHA-256(K_names, path)` where `path` is the normalized relative path (NFC, `/`).
Deterministic: all trusted devices compute the same identifier for the same file and the same
key, from one version to the next. It changes with the key.

### 6.3 Encrypted blocks

For a plaintext block `P` (at most 1 MiB) with hash `h = SHA-256(P)`:

```
k_b      = HMAC-SHA-256(K_data, h)
C        = AES-256-GCM(key = k_b, nonce = 0¹², plaintext = P, associated data = "hlekkr-block-v1")
block_id = SHA-256(C)
```

- Convergent encryption under a secret key: the same block yields the same ciphertext on all
  trusted devices, which enables deduplication, sending only the modified blocks, and resuming.
- The zero nonce is safe because each key `k_b` encrypts only a single plaintext (the one it is
  derived from): two encryptions with the same key produce the same ciphertext. Reuse with two
  different plaintexts would require a SHA-256 collision.
- Accepted leak: the node sees the equality of two blocks and their size (plaintext size + 16).
- Reading: check `SHA-256(C) = block_id` (expected value), decrypt (GCM tag), then check
  `SHA-256(P) = h` (expected value). Any failure is tampering.
- A trusted device keeps, per folder, the mapping `(key_id, h) → block_id` of the blocks it has
  encrypted. When the node requests `block_id` from it, it looks up `h`, rereads the block from a
  local file (hash verified), encrypts it and checks that the result does hash to `block_id`
  before sending it. The mapping of a block goes with the last local file that has it. That of a
  key goes once another one has replaced it and no node of the folder may ask for anything under
  it: each one retired it (§6.6), or presented entries sealed with the current key and none sealed
  with that one.

### 6.4 Sealed entries

The node stores, per file, a plaintext **envelope** and a **sealed entry**:

```
Envelope { folder_id, file_id (32 B), generation, key_id (16 B), version vector,
           deleted, encrypted blocks [ (block_id, size) ] }
sealed  = AES-256-GCM(K_meta, random 12-byte nonce,
                      plaintext = complete FileInfo, associated data = envelope bytes)
```

- The envelope is serialized only once, by the device that seals; its bytes are stored and
  retransmitted as is, and serve as associated data. The node can read it (it needs to, to
  compare versions and know which blocks to keep) but not modify it.
- The plaintext `FileInfo` contains: path, type, size, modification time, permissions, deleted,
  version vector, device that authored the version, symbolic link target, list of blocks
  `(h, size, block_id)`, and the digests of the earlier contents this version derives from
  (`docs/DECISIONS.md` D62). These digests are SHA-256 over the type, the size and the block
  hashes of an earlier state of the file: like the block hashes they are computed on the
  plaintext, so they stay in the sealed part and never appear in the envelope. They decide
  whether a version replaces another without a conflict copy; they protect nothing.
- Random nonce (`cipher.NewGCMWithRandomNonce`): the bound of 2³² encryptions per key is far
  beyond personal use; the key changes with each generation.
- Entries marked invalid (local modification of a receive-only folder, file that an exclusion
  covers now) are not sealed: they are sent to no one. The node may have heard of the version before
  that one, and be waiting for its blocks, which it will not get any more: the device gives it the
  `file_id` of the file, and nothing else (`withdrawn`, `docs/PROTOCOL.md`).

Unsealing by a trusted device, each point being checked:

1. key `(generation, key_id)` known; otherwise the entry is **unreadable** (key not yet
   received), counted and reported, but this is not tampering;
2. GCM decryption succeeds with the envelope as associated data;
3. `folder_id` of the envelope = expected folder;
4. `HMAC(K_names, FileInfo path)` = `file_id` of the envelope;
5. version vector, deletion flag and block list (`block_id` and ciphertext size = plaintext
   size + 16) identical between the envelope and the `FileInfo`;
6. no regression: the trusted device keeps, for each node and each path, the retained entry, the
   key that sealed it, and the **join** of the versions of every entry it retained from that
   node for that path (for each counter, the highest value seen). Under one key, hence one
   `file_id`, the node only replaces an entry with one whose version dominates it. A version
   earlier than the retained one is therefore tampering. So is a concurrent one, unless the node
   has announced a new index since (see below): it is then tampering only when it is earlier than
   the join. The version of the retained entry itself is that entry presented again. Between two
   keys no such order exists: the node holds an entry for each of them, and cannot know that both
   are about the same file;
7. no superseded key: an entry sealed with a key other than the device's current key `K`, of a
   generation lower than or equal to that of `K`, is ignored once the node has declared that key
   retired (§6.6), and in any case once `K` has been the device's current key for seven days.

Any failure of points 2 to 6 produces the event and the problem `vault-tampered` ("données altérées
par un nœud non fiable", data tampered with by an untrusted node); the entry is ignored and no local
data is modified. A failure of point 7 produces an event, and no problem of tampering: an honest
node may still hold the change of a device that has not received `K`. The seven days of point 7 do
not depend on the node: whoever holds an old key (a revoked device, an old recovery sheet) could
otherwise keep it alive for ever, since a node need only never declare it retired. An entry ignored
for that reason stays on the node, and the problem `vault-purge-blocked` (§6.6) says how many there
are.

They are counted from the moment when the device first sees `K` as its current key, by the clock
that the index of the folder keeps for its clean-ups, not by the date of the computer. A computer
without a battery is late until the network gives it the time: a delay counted by its date would be
over at that moment, and the change of a device that has not received `K` yet refused from the first
day. That clock moves with each clean-up, at every start and then every six hours, by the time since
the previous one, a day at most. A wrong date is therefore worth a day at most, and so is the time
during which the device is off: the delay is longer on a device that is rarely on.

The references of point 6 outlive a new index of the node (its store was lost and rebuilt): a
node that announces a new index and presents an earlier version is reported like any regression.
A rebuilt node may honestly hold the other branch of a conflict, hence the exception for
concurrent versions; the join keeps that exception from opening a way back: after the other
branch was accepted, a version earlier than the first branch is still earlier than the join.
They are forgotten only when the node is removed. A rebuilt node that lost the latest version of
a file is therefore reported until a trusted device sends it a version that is not earlier.

An unsealed entry is treated as an index entry **of the node**: for the decision (`SPEC.md` §8),
the node is a remote device like any other, safeguards included. The fields specific to sealing
(`block_id`, key) are stored separately and never end up in a local entry nor in an index sent to
a trusted device.

Two entries for the same path sealed with different keys (rotation in progress): the more recent one
is retained; with equal versions, the one whose key comes first in the order that designates the
current key (§6.1), because the other one is what a purge removes (§6.6). With concurrent versions,
the one the device does not have yet, or the one whose key comes first when it has neither. In that
last case the device reads the index of the node once more after it has received what it retained
(at once, if that is the deletion of a file it does not have), and then takes the other one: it may
be the only copy of a change, and has to end as a conflict like any other (`SPEC.md` §8), not as an
entry nobody sees. Equal versions with different contents are treated as concurrent ones: two
devices that each settled a conflict with what they knew of it can give the same version to
different contents. An entry the node presented only before it announced a new index is not kept
against one it presents now: it may be gone, and what the node has left may be all there is.

### 6.5 What the node does

- It keeps, per `file_id`, a single entry: the latest one received whose version strictly
  **dominates** the one it has. It adopts it only after obtaining all its encrypted blocks (hash
  verified), from the device that announced it or from another trusted device.
- Concurrent version: it keeps the one it has. The author of the other version reads it on the
  node, sees the conflict and resolves it like any conflict (`SPEC.md` §8), which produces a
  version that dominates both.
- When a device withdraws a file, it stops waiting for the version that this device announced. It
  keeps the entry and the blocks it has: a withdrawal is not a deletion.
- It scans nothing and decides nothing else. It transmits its entries to the trusted devices that
  share the folder.
- Blocks that no entry references any more: kept for the trash retention period (`SPEC.md` §8),
  then deleted.
- A block whose file is lost or no longer matches its identifier is not served. The node reports
  it and asks it again of the trusted devices, by the same identifier, until it has it.
- Storage: an SQLite index (envelopes, sealed entries, identifiers) and a block store (one file
  per `block_id`), with no plaintext directory tree at all. What is received is recorded in batches,
  once it is on the disk: a node that stops asks again for what it had not recorded.

It can neither read, nor forge, nor modify an entry or a block without detection (§6.3, §6.4),
nor move an entry from one file to another (the identifier is in the associated data), nor
fabricate a deletion (that requires a sealed entry), nor announce or revoke a device (§4), nor
add a folder key or a restore key (accepted only from trusted devices). It can withhold data,
serve old data to a device that knows nothing more recent, or erase everything. It sees: opaque
identifiers, key identifiers, number of files, sizes, block equality, version vectors (hence
which devices make changes and how often), which device stops sharing which of these files, activity
times, folder identifiers, and the description of the group (§4): the identifier, the name, the
addresses, the trust level and the hub flag of each device, with the dates of the announcements and
revocations.

It does not receive the problem lists of the trusted devices (`ProblemReport`,
`docs/PROTOCOL.md`), which name files. It sends its own; a trusted device accepts it only if it
is the node's own list, and refuses its requests to clear warnings.

### 6.6 Current key change, rotation, purge

When the current key of a trusted device changes (rotation done locally, or a key of a more recent
generation, or a smaller one of the same generation, that comes from another device or from a
recovery sheet), it resends **all** its entries, sealed with the new key, to each node that shares
the folder. The index identifier it gives the node depends on its current key: the node drops what
it had received under the previous one, and a resend that was interrupted resumes where it stopped.

Any key that it did not have, current or not, also makes it read the whole index of each node again
(`resend` in `ClusterConfig`), for the entries that were unreadable to it. That request is kept
until the index was read to its end: neither a lost connection nor a node that was away cancels it.
The key may come while such entries are being opened, and the device may stop between storing it and
asking. It therefore asks again whenever it finds, after an update of the node or at the start of a
session, entries noted as sealed with an unknown key that it has by then.

**Purge.** A resend leaves the entries of the older keys on the node, next to the new ones: the
file identifier depends on the key (§6.2), so the node cannot tell which ones hold the same file.
Only a trusted device can. An entry sealed with an older key may be the only copy of a file: the
device that made it is lost, or was lost in the middle of its resend. It is therefore forgotten
only once a trusted device opened it and found on the same node, for the same path, an entry
sealed with the current key and at least as recent. Having nothing left to receive proves nothing:
a device that holds a wrong key, or that has received the first entries only, is in that case too.

To this end a trusted device notes every entry a node sends it: file identifier, key, version, and,
when it could open it, the path and a digest of what the entry holds. The note is complete up to
the sequence number `s` when the index was read from its start to `s` without a gap
(`prev_sequence`, `docs/PROTOCOL.md`). For a node it knew before it kept this note, or whose index
is new, it reads the index again from its start.

A trusted device whose current key is `K`, of generation `g`, asks a node to forget a key `K'` when

1. it has read everything the node announced (`max_sequence`);
2. the generation of `K'` is at most `g`, and `K'` is not `K`;
3. it opened every entry sealed with `K'`, and the node holds for the same path an entry sealed
   with `K`, accepted by the checks of §6.4, whose version dominates, or is equal with the same
   content.

It sends `VaultPurge { folder, key_id of K, g, key_id of each K', index_id, s }`. The request is
worked out again each time from what the node holds; it is never repeated as it was.

The node checks what it can by itself, and forgets nothing if one point fails:

- at least one key is named, and `K` is not among them;
- `index_id` is its own and `s` is not above its own counter (its store did not go back in time);
- `K` is not retired, and seals entries of generation `g` in this store;
- no key to forget sealed an entry numbered above `s`, one of a generation above `g`, or more
  entries than `K`: every path under `K'` has its own entry under `K`, so there cannot be more of
  them;
- every block of the entries sealed with `K` has its file on the disk, with its size. One that the
  disk lost is asked for again (§6.5); until it is back, what it held may be left under the old key
  only.

It then deletes the entries sealed with the named keys, and right away, without waiting for the
trash retention, the blocks that no other entry references: they would remain readable with the old
key. It does not keep those it was receiving for such an entry either. A node that stops in the
middle finishes when it starts again. It records these keys as
**retired**: any entry sealed with one of them is refused from then on. It announces the retired
keys in its `ClusterConfig`: a trusted device whose current key is retired displays a warning
(outdated key, to be received from a trusted device over a direct connection), and resends
everything once it has the current one.

A device of version 0.14.4 or before names no key in its request, which is refused. No request is
sent to a node that does not announce `max_sequence`: it would delete the entries of every other
key without any of these checks. In both cases the old entries simply stay until both sides are
up to date.

A device sends what its own index holds, the deletions of files that it never had included
(`SPEC.md` §8). It has no such entry for a name that it excludes, nor for one on a disk that is
away: the entry of that deletion would stay under the old key, with everything else that key
sealed. The device seals such a deletion again with its current key as it read it, version
included, and sends it to the node; two deletions of the same file, each made without knowing of
the other, become one whose version is the join of theirs. The deletion remains known, and a device
that was away meanwhile does not bring the file back.

An old key whose entries cannot all be found again keeps opening them. The problem
`vault-purge-blocked` ("ancienne clé encore ouverte sur un nœud non fiable", old key still open on
an untrusted node) counts the ones that nothing will move forward by itself: entries that fail the
checks of §6.4, entries ignored because their key was superseded too long ago (a device that never
received the current key made them), and files that this device does not take, whether it has them
or not: the ones its exclusion patterns name, those that were changed here in a receive-only folder,
and what others changed or deleted in a send-only one. It has nothing to receive for them, and its
own entry, if there is one, is not sent (§6.4) or does not include the version of the node. An entry
that it is about to take, or the second side of a conflict that it has yet to read, is not counted.

**What a node lacks.** An entry that cannot be sealed, because its file cannot be read for instance,
does not hold back the ones that follow: it is noted, shown, and tried again. The node goes on from
the last number that it received, and never asks for that one. The note is therefore kept when the
folder is no longer shared with the node: shared with it again, the node goes on from where it was.
Version 0.14.4 makes no note. A device that takes up an index that it did not send from its start in
a later version compares, once it has read the whole index of the node: each of its entries,
numbered up to the last one the node received, for which the node holds none under the current key
that is at least as recent, takes a new number and is sent again. That is done once for an index:
the node may also lack an entry because it still waits for its blocks. An entry that is marked
invalid (§6.4) is left alone, and so is a file over the size limit in force, until that limit is
lifted.

The device applies point 7 of §6.4 to what the node sends. Without it, whoever holds a retired key
(a revoked device, an old recovery sheet) and controls the node could still have a change accepted,
a deletion included, by sealing it with that key under a version that dominates. Until a key is
retired its entries are read: they may exist under that key only. Not for ever: seven days (§6.4)
after it adopted `K` the device stops, retired or not.

Rotation after the revocation of a trusted device (`SPEC.md` §14): new generation `g+1` created
by a trusted device, distributed to the remaining trusted devices, then the mechanism above (full
resend, purge). Manual trigger in version 1. Limit: a key only travels between trusted devices
over a direct connection; a device that reaches its peers only through the node does not receive
the new key (it reports this).

It is asked for in every folder shared with the revoked device, and in those that were taken back
from it before while their current key is still one it has. To this end each device notes, next to
the keys of a folder, the devices it exchanged them with and the highest generation each one has
(a version up to 0.14.4 did not: at the first start, the devices a folder is shared with are taken
to have its keys). The need is recorded before the device leaves the configuration.

### 6.7 Recovery sheet

Contents, produced by a trusted device:

- a restore secret `R`, 32 random bytes, specific to each sheet;
- for each folder entrusted to a node: identifier, label, all its keys (generation and `K`);
- for each node: `DeviceID` and known addresses;
- the date of production, always later than that of the records already known (below): dated by a
  clock that is late, the record of a new sheet would be the first one the devices drop;
- a checksum: the first 8 bytes of the SHA-256 of everything before it in the serialized message.

Text: `HLEKKR-RECOVERY-V1:` followed by the base32 (RFC 4648, uppercase, no padding) of the
protobuf message `RecoverySheet`, printed in groups of six characters; the same text as a QR code
when it fits. The sheet gives access to all the data: keep it like the key to a safe.

When reading, case, spaces, line breaks and any text preceding the prefix are ignored; `0`, `1` and
`8`, which base32 does not have, are read `O`, `I` and `B`. The sheet ends with the checksum that is
right for what precedes it, and the text that follows is ignored: a retyped sheet, or the complete
output of the command that printed it, can be read back.

A copy of a sheet printed on several pages also has, between two lines of the sheet, what stands at
the foot of a page and at the head of the next one. When no checksum is right in the text as it
comes, it is read by lines: those that are as long as most are taken, or the end of a longer one,
where a viewer joined two pages, and the others are left out. As the last line of a sheet is
shorter, each of the lines left out (32 at most) is tried as that one, after the lines taken before
it. The checksum tells which of these readings is the sheet.

A sheet copied with a mistake must not pass for a good one: a wrong key restores nothing, and no
one can tell why. When no checksum is right in any reading, every replacement of one character is
tried in each of them, for a sheet of 8 KiB at most (several dozen folders). If a single message
comes out right, it is the sheet, and the result of the restore says that a character was corrected;
otherwise the text is refused.

A sheet printed by version 0.14.4 or before has no checksum. It is read if it is whole (its last
field, the date, is there, every folder has a key and nothing is left undecoded), and the result
of the restore warns that a wrong character in a key goes unnoticed. As nothing tells which reading
is right, it must also end where a line ends, no line made mostly of groups of six characters may be
left out, and only one sheet may come out of all the readings. Those versions read the sheets that
have a checksum, and ignore it.

Restore key pair, derived from `R` (same construction as the identity, §1):

```
seed_ed = HKDF-SHA-256(R, salt = "hlekkr-recovery-v1", info = "ed25519", 32 bytes)
seed_ml = HKDF-SHA-256(R, salt = "hlekkr-recovery-v1", info = "mldsa65", 32 bytes)
```

The device that produces the sheet keeps only its public **record** `RecoveryRecord { Ed25519 public
key, ML-DSA-65 public key, date, covered [(folder, key_id)], nodes [DeviceID], held_by [DeviceID]
}`. The records travel in `ClusterConfig` to all devices, nodes included, and are accepted only from
a trusted device (sixteen at most, the most recent ones). One dated ahead of the clock of the device
that receives it is kept as the latest of those it knows, without its date: a device with a wrong
clock, or a compromised one before it was revoked, would otherwise keep every sheet made later out
for years. A device that restores from a sheet records it too: it is the proof that the sheet
exists. The record is on the disk of the device that makes a sheet before the sheet is given out:
when it cannot be written, there is no sheet.

`R` is made for one sheet: two texts that have the same one and not the same keys, or not the same
nodes, are two copies of that sheet, and one of them has a mistake that no checksum caught (a sheet
of version 0.14.4 or before, below). A device tells by the record it knows. It cannot tell which
copy is right, and does not mix them. If a folder that is on the device has a key that only the
other copy gave, the sheet is refused before anything is written, and the message says why.
Otherwise the copy in hand counts: its record takes the place of the one known, whose `held_by`
stays, since the nodes have the record of that same sheet; and the keys that only the other copy
gave to a folder removed since are left unused (§6.1), even when the two copies have another key in
common.

A node accepts a sheet only once it has received its record. A sheet made while every node is away
opens nothing until one of them has met a device that has the record, and never will if that device
is lost first. A record therefore says which of the nodes of the sheet are known to have it,
`held_by`: none when the sheet is made. A node tells that it has a record by listing it in its own
`ClusterConfig`, which every version does. A trusted device that receives this list adds this node,
and no other one, to its own copy of the record. Trusted devices add up what they tell each other,
and what is added is saved and passed on like a new record; nothing is ever taken out. An untrusted
node is not sent the field, which would tell it who else has the record.

`held_by` decides on a warning only (below): no sheet is accepted or refused because of it, and a
node that lies about itself could as well refuse the sheet. A version up to 0.14.4 does not write
it, and passes on the first copy it received as it is. In a record without the field, a node that
was seen after the date of the sheet, by this device or by another one, counts as having it.

Restore: the new device connects to the node with, in `Auth.recovery_proof`, the message
`RecoveryProof { Ed25519 public key, DoubleSign("hlekkr-recovery-v1", "hlekkr-recovery-v1" ‖
0x00 ‖ ekm) }` (§1, §3). The node, facing an unknown client, looks up the record of this public
key and verifies both signatures with its keys. The proof is bound to the channel (`ekm`): it
cannot be replayed. The proof opens a vault only if that vault holds at least one entry sealed
with a key the record covers; a proof that opens no vault is refused. On success, the client is
registered as a trusted device for this node only (which has no power over the other devices; it
is announced to no one), and those vaults are shared with it. It then reads the sealed entries
with the keys of the sheet and rebuilds the folders, each in an empty directory. Only a node that
holds at least one vault examines a proof; a trusted device never accepts one.

A device registered this way is **restored**: the node knows it through the sheet alone, and
gives it what the sheet gives, nothing more.

- It reads and writes the vaults its sheet opens, and only those. A folder it offers is accepted
  only if a vault of that folder exists and its sheet opens it; it creates no vault. After each
  purge, and at startup, a vault its sheet no longer opens is taken away from it; a restored
  device left with no vault is removed.
- One that renews a folder key itself (§6.6) keeps the vault, although the purge it asks for leaves
  nothing there that its sheet opens: it sealed every entry again, and gains nothing by it. The node
  adds the key to keep to those of the sheet of this device, and records that before it forgets
  anything: stopped in between, it would take the vault away when it starts again. It does so only
  if no other device announced an entry under that key. A renewal made on another device thus always
  puts out the holder of a stolen sheet, who could otherwise be the first to ask for the purge,
  after announcing the entries he was sent as his own. Two restored devices that both seal with the
  new key are both put out. The sheet itself opens nothing more.
- A device that is removed this way is told: refused connections alone would let its user believe
  that all is well. No statement names it, so the node sends it an empty `ClusterConfig`, which says
  that nothing is shared with it, before it closes the session. It lets it in for that alone, once,
  when it calls later.
- The node ignores, with a visible event, the statements (§4) and the recovery records it sends.
  Otherwise the holder of a sheet that still opens one vault could announce a second identity,
  or register a record of its own, and reach the other vaults through it.
- It becomes an ordinary trusted device of the node when a trusted device that is not restored
  announces it as trusted (it was paired with the group), or when it is paired with the node
  itself.
- The node marks it as restored in its configuration, in the same write that adds it, and keeps the
  keys of its sheet in its state. If the state is lost, the device is still restored, and gets
  nothing more until it presents its sheet again. A restored device that presents a sheet gets
  what this one opens as well.

After a restore that follows the loss of every other device, the restored device goes on using the
node for its folders. To have the node accept the devices it pairs later, and the sheets it makes,
it is paired with the node first. Until then no sheet opens the node once the key was renewed.

The sheet names none of the former devices, and the node still trusts them all: a stolen one goes on
reading and writing the vaults there. Renewing the keys does not put it out: it only reads no more
what is sealed from then on. The restored device revokes it by its `DeviceID` (§4), which the node
lists. The node follows that revocation once it is paired with the restored device. One signed
before is ignored like its other statements, and the pairing brings it.

On the side of the restoring device, the secret `R` stays in the secret storage as long as a node
of the sheet has not accepted it (warning "restauration en attente", i.e. restore pending); it is
erased as soon as all of them have accepted it. A node has accepted it when its `ClusterConfig`
lists a folder: an open connection does not tell, a node of an older version that is being paired
takes one from any device. A node that no longer exists would keep the secret there for ever:
removing it from this device, or giving it up there, ends the wait, and the secret goes with the
last one. The same sheet can be used again on the same device: the folders already there stay
where they are, shared with the nodes of the sheet, and the proof is presented to the nodes again,
which are also called at the addresses of the sheet. An untrusted node never uses a sheet: it would
hold the folder keys.

The proof is sent only to the nodes listed on the sheet and, while the restore waits, to the
untrusted nodes the user adds to this device: one may have replaced a node of the sheet since. It
tells them nothing but the public key of the sheet, and they cannot use it on another connection.

The proof goes with a connection that the restoring device opens, once the sheet is there. While a
restore waits for a node, a connection that cannot have carried it (opened by the node, or on its
way when the sheet was used) is replaced by a new one, at once when the device opened it, otherwise
as soon as the node has shown that it lists no folder. A node that saw the proof and lists none
sees it again every five minutes: it may have received the record since.

Limit: a new device has seen nothing before the restore; it cannot tell an old valid version,
presented by the node in place of the latest one, from the latest one. The checks of §6.4
(regression) only protect the devices that have already seen a more recent version.

What the state of a device contains, node included: restore public keys only. Only the sheet
allows a restore. Without a sheet and without a surviving trusted device, the data of the node is
unrecoverable.

Problem "no recovery sheet": a folder shared with a node whose current key `(folder, key_id)`
is covered by no known record that names one of the nodes that keep the folder. After a key
rotation, or once its nodes have been replaced, the sheet therefore has to be made again. A record
made by version 0.14.4 or before names no node, and counts for all of them.

Problem "recovery sheet not received": of the sheets that cover this key and name such a node, the
latest, the one the user has just printed, opens nothing yet: none of these nodes is known to have
its record. While one of them is connected, it is given a minute to say so. Not said of a node that
a restore waits for, which has its own warning.

A sheet made before a rotation stops opening a vault once the purge (§6.6) has removed the
entries sealed with its keys: its holder can then neither read that vault nor, as a device
trusted by the node, ask it for a purge of its own, whether it registers after the purge or was
registered before it, unless it made that rotation itself. Until that purge the old sheet still
reads what the old keys sealed. Consequence: a vault that holds nothing yet accepts no sheet.

Limit: the holder of a stolen sheet who is registered can stay after a renewal, by leaving under the
old key an entry that nobody opens, which prevents its purge, or by making a renewal of his own. The
other devices then say that they cannot read what he wrote, or that the old key stays. Removing him
on the node itself, which can remove a restored device, ends it.
