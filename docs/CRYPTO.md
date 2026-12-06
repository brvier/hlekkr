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
- Short identifier for version vectors: the first 8 bytes of the `DeviceID` (big-endian unsigned
  integer). A collision is tolerated in the sense that it only breaks the ordering of the versions
  of two devices of the same group, with negligible probability (2⁻⁶⁴ per pair).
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
2. a client that does not know the device's `DeviceID` (an Internet scan against the hub) gets
   nothing, not even the TLS handshake;
3. no constant string on the network: to anyone who does not know the `DeviceID`, the preamble
   is random.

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
4. the device is not revoked.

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
level, `hub` option, addresses, issue date (Unix seconds, issuer's clock), 16 random bytes.
Maximum size of a `body`: 8 KiB.

### Public key registry

Each device keeps the public keys (Ed25519, ML-DSA-65) of the devices it knows. A key enters the
registry only through one of these two paths:

- an authenticated session (§3): the keys were verified against the peer's `DeviceID`;
- an accepted announcement: `SHA-256(Ed25519 key ‖ ML-DSA key)` of the announcement = target
  `DeviceID`.

The registry makes it possible to verify a statement issued by a device never met directly.

### Acceptance

A received statement (directly, in a `ClusterConfig` or in a pairing response) is accepted if and
only if:

1. `body` decodes and does not exceed the maximum size;
2. the issuer's keys are in the registry (the issuer may be the local device);
3. both signatures are valid;
4. the issuer is, for the recipient, a non-revoked trusted device, or the recipient itself;
5. for an announcement: the keys of the target device yield its `DeviceID` again, and the target
   device is not the recipient.

An issuer that is known but untrusted: the statement is ignored and produces a visible event and
`warning` state (`SPEC.md` §5). An unknown issuer: the statement is silently ignored; it will be
offered again by the next `ClusterConfig`, once the issuer is known. A batch of statements is
therefore processed until a fixed point is reached, whatever its order.

Effects:

- **announcement** of an unknown device: it is added with the name, the trust level, the `hub`
  option and the addresses of the announcement, and "introduced by" the issuer; visible event. An
  announcement never changes the trust level of an already known device: only an explicit pairing
  on the local device sets it (`SPEC.md` §14);
- **revocation**: the target device is removed from the configuration and from all folders, and
  its sessions are closed. A revocation that targets the local device is kept and reported, with
  no other local effect.

A revocation is final against any announcement of the same device that is earlier or equal
(issue date): replaying an old announcement does not reintroduce it. Only an announcement
**later** than the revocation, hence resulting from a new explicit pairing on a trusted device,
reintroduces it. Dates come from the issuer's clock: a clock skew between two trusted devices can
cause a legitimate reintroduction to be ignored (it is then enough to redo the pairing).

Accepted statements are kept (for each target device: the latest announcement and the latest
revocation) and relayed by all nodes, untrusted ones included: immediate sending to connected
peers (`DeviceAnnounce`, `DeviceRevoke`) and complete list in each `ClusterConfig` (at most
1,000 statements).

## 5. Pairing

### Tokens and payloads

- Token: 32 random bytes, single use, valid for 5 minutes, encoded in base32 in the payload. The
  creator of the token keeps only `SHA-256(token)`, the trust level and the folders to share, and
  compares in constant time. An attempt with a wrong token does not consume the token (256 bits
  cannot be guessed) but produces an event.
- Two directions (`SPEC.md` §5):
  - `hlekkr://pair?id=…&token=…&addr=…&hub=…`: created by a member A, used by the new
    device B;
  - `hlekkr://join?id=…&token=…&addr=…`: created by the new device N, used by a member A
    ("adopt").
- `id` is the creator's `DeviceID`; `addr` its addresses; `hub` public addresses of hubs known to
  the creator, tried after `addr`.

### Pairing window

While a token is valid, the creator accepts an authenticated (§3) but unknown device: as server
when that device calls it, or as client when the creator calls it back (below). Such a session
can carry only one message, `PairRequest`, within 20 s; any other message or any failure closes
the connection without detail. Accepted leak: during the window, any client learns the ML-DSA key
and the name of the creator (its `Auth`). Outside the window, an unknown client is rejected
before the server sends anything (§3).

### Flow

In both directions, whoever uses the payload calls the creator with expected `DeviceID` = `id`
from the payload (§3, steps 1 to 3), and **sends the token only after** this verification. A
network intermediary can therefore neither obtain the token nor impersonate the creator.

`pair` direction (A creates, B uses):

1. B → A: `PairRequest { token, name, addresses, hub }`.
2. A checks the token, records B with the trust level of the token, issues the signed
   announcement of B (§4) and replies `PairResponse { accepted, trust, statements, name,
   addresses, hub }`. The statements describe the group: for each device known to A, a valid
   announcement; A signs one for each device whose keys it knows and that does not have one yet.
3. B records A as a trusted device, then processes the statements (§4).

`join` direction (N creates, A uses):

1. A knows the keys of N from the handshake; it signs the announcement of N with the trust level
   chosen on A.
2. A → N: `PairRequest { token, name, addresses, hub, trust granted to N, statements }`.
3. N checks the token, records A as a trusted device, processes the statements (§4) and replies
   `PairResponse { accepted, name, addresses, hub }`.
4. A records N with the chosen level and broadcasts the announcement.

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
  (§3), together with all the known keys of the folder. It is never transmitted to a node nor
  relayed by one. Reception: only from a trusted device (otherwise: ignored, visible event).
- Creation: when adding a folder that no peer offers. A folder accepted from an offer waits for
  the key from a trusted device.
- **Several keys per generation** (D11, revised in phase 4). Two devices that create the same
  folder before exchanging their keys, or that rotate the key at the same time, produce two keys
  of the same generation. Each device keeps **all** the keys it receives: an entry sealed with any
  of them stays readable. The **current key**, the one used for sealing, is the key of the highest
  generation, then the smallest (bytewise order): as soon as they know the same keys, all devices
  choose the same one. An event reports two keys of the same generation.
- Storage: `folder-keys` secret (§1: `0600` file on Linux, Keystore on Android).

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
  before sending it.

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
  `(h, size, block_id)`.
- Random nonce (`cipher.NewGCMWithRandomNonce`): the bound of 2³² encryptions per key is far
  beyond personal use; the key changes with each generation.
- Entries marked invalid (local modification of a receive-only folder) are not sealed: they are
  sent to no one.

Unsealing by a trusted device, each point being checked:

1. key `(generation, key_id)` known; otherwise the entry is **unreadable** (key not yet
   received), counted and reported, but this is not tampering;
2. GCM decryption succeeds with the envelope as associated data;
3. `folder_id` of the envelope = expected folder;
4. `HMAC(K_names, FileInfo path)` = `file_id` of the envelope;
5. version vector, deletion flag and block list (`block_id` and ciphertext size = plaintext
   size + 16) identical between the envelope and the `FileInfo`;
6. no regression: the trusted device keeps, for each node and each path, the retained entry and
   the key that sealed it. Same key (hence same `file_id`) and strictly earlier version:
   tampering (the node only replaces an entry with a version that dominates it).

Any failure of points 2 to 6 produces the event and the problem "altération détectée" (tampering
detected); the entry is ignored and no local data is modified.

An unsealed entry is treated as an index entry **of the node**: for the decision (`SPEC.md` §8),
the node is a remote device like any other, safeguards included. The fields specific to sealing
(`block_id`, key) are stored separately and never end up in a local entry nor in an index sent to
a trusted device. Two entries for the same path sealed with different keys (rotation in
progress): the more recent one is retained; with equal or concurrent versions, the one with the
current key.

### 6.5 What the node does

- It keeps, per `file_id`, a single entry: the latest one received whose version strictly
  **dominates** the one it has. It adopts it only after obtaining all its encrypted blocks (hash
  verified), from the device that announced it or from another trusted device.
- Concurrent version: it keeps the one it has. The author of the other version reads it on the
  node, sees the conflict and resolves it like any conflict (`SPEC.md` §8), which produces a
  version that dominates both.
- It scans nothing and decides nothing else. It transmits its entries to the trusted devices that
  share the folder.
- Blocks that no entry references any more: kept for the trash retention period (`SPEC.md` §8),
  then deleted.
- Storage: an SQLite index (envelopes, sealed entries, identifiers) and a block store (one file
  per `block_id`), with no plaintext directory tree at all.

It can neither read, nor forge, nor modify an entry or a block without detection (§6.3, §6.4),
nor move an entry from one file to another (the identifier is in the associated data), nor
fabricate a deletion (that requires a sealed entry), nor announce or revoke a device (§4), nor
add a folder key or a restore key (accepted only from trusted devices). It can withhold data,
serve old data to a device that knows nothing more recent, or erase everything. It sees: opaque
identifiers, key identifiers, number of files, sizes, block equality, version vectors (hence
which devices make changes and how often), activity times, folder and device identifiers.

It does not receive the problem lists of the trusted devices (`ProblemReport`,
`docs/PROTOCOL.md`), which name files. It sends its own; a trusted device accepts it only if it
is the node's own list, and refuses its requests to clear warnings.

### 6.6 Current key change, rotation, purge

When the current key of a trusted device changes (rotation done locally, key of a more recent
generation received, or smaller key of the same generation received), it resends **all** its
entries, sealed with the new key, to each node that shares the folder. The device records, per
folder and per node, the key with which it has sent everything.

Purge: a trusted device asks the node to forget the other keys when, for that folder,

1. it has nothing left to receive;
2. each of its local entries is present on the node, sealed with the current key `K` (of
   generation `g`), with the same version;
3. no entry of the node remained unreadable during the session.

It then sends `VaultPurge { folder, key_id of K, g }`, once per key. The node deletes every
entry sealed with another key of a generation lower than or equal to `g`, and right away, without
waiting for the trash retention, the blocks no longer referenced: they would remain readable with
the old key. It records these
keys as **retired**: any entry sealed with a retired key, or of a generation lower than `g`, is
refused from then on. It announces the retired keys in its `ClusterConfig`: a trusted device
whose current key is retired displays a warning (outdated key, to be received from a trusted
device over a direct connection).

The entries deleted by a purge belong to devices whose current key is not `K`; when they adopt
it, they resend everything. Their data is therefore never lost: it stays on those devices, and
comes back to the node as soon as they have the current key.

Rotation after the revocation of a trusted device (`SPEC.md` §14): new generation `g+1` created
by a trusted device, distributed to the remaining trusted devices, then the mechanism above (full
resend, purge). Manual trigger in version 1. Limit: a key only travels between trusted devices
over a direct connection; a device that reaches its peers only through the node does not receive
the new key (it reports this).

After a key change, a trusted device asks the node again for its whole index (`resend` in
`ClusterConfig`) to read the entries that were unreadable to it.

### 6.7 Recovery sheet

Contents, produced by a trusted device:

- a restore secret `R`, 32 random bytes, specific to each sheet;
- for each folder entrusted to a node: identifier, label, all its keys (generation and `K`);
- for each node: `DeviceID` and known addresses;
- the date of production.

Text: `HLEKKR-RECOVERY-V1:` followed by the base32 (RFC 4648, uppercase, no padding) of the
protobuf message `RecoverySheet`, printed in groups of six characters; the same text as a QR code
when it fits. When reading, case, spaces, line breaks and any text preceding the prefix are
ignored: a retyped sheet, or the complete output of the command that printed it, can be read
back. The sheet gives access to all the data: keep it like the key to a safe.

Restore key pair, derived from `R` (same construction as the identity, §1):

```
seed_ed = HKDF-SHA-256(R, salt = "hlekkr-recovery-v1", info = "ed25519", 32 bytes)
seed_ml = HKDF-SHA-256(R, salt = "hlekkr-recovery-v1", info = "mldsa65", 32 bytes)
```

The device that produces the sheet keeps only its public **record**
`RecoveryRecord { Ed25519 public key, ML-DSA-65 public key, date, covered [(folder, key_id)] }`.
The records travel in `ClusterConfig` to all devices, nodes included, and are accepted only from
a trusted device (sixteen at most, the most recent ones).

Restore: the new device connects to the node with, in `Auth.recovery_proof`, the message
`RecoveryProof { Ed25519 public key, DoubleSign("hlekkr-recovery-v1", "hlekkr-recovery-v1" ‖
0x00 ‖ ekm) }` (§1, §3). The node, facing an unknown client, looks up the record of this public
key and verifies both signatures with its keys. The proof is bound to the channel (`ekm`): it
cannot be replayed. On success, the client is registered as a trusted device for this node only
(which has no power over the other devices; it is announced to no one), and the vaults of the
folders the record covers are shared with it. It then reads the sealed entries with the keys of
the sheet and rebuilds the folders, each in an empty directory. Only a node that holds at least
one vault examines a proof; a trusted device never accepts one.

On the side of the restoring device, the secret `R` stays in the secret storage as long as a node
of the sheet has not accepted it (warning "restauration en attente", i.e. restore pending); it is
erased as soon as all of them have accepted it. The proof is sent only to the nodes listed on
the sheet.

Limit: a new device has seen nothing before the restore; it cannot tell an old valid version,
presented by the node in place of the latest one, from the latest one. The checks of §6.4
(regression) only protect the devices that have already seen a more recent version.

What the state of a device contains, node included: restore public keys only. Only the sheet
allows a restore. Without a sheet and without a surviving trusted device, the data of the node is
unrecoverable.

Problem "no recovery sheet": a folder shared with a node whose current key `(folder, key_id)`
is covered by no known record. After a key rotation, the sheet therefore has to be made again.
