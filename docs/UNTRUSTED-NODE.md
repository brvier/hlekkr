# Untrusted node and recovery sheet

An untrusted node is a machine to which you entrust your folders **without entrusting it with
their content**: a rented server, a machine at a friend's place, a hub outside the home. It keeps
an encrypted copy of each folder shared with it, passes it on to the trusted devices, and can
read nothing of it: neither the file names, nor their content, nor the tree.

Exact construction and limits: `docs/CRYPTO.md` §6. Decisions: `docs/DECISIONS.md` D20 to D24.

## What it is for

- **Relay**: two trusted devices that never reach each other directly (a phone on 4G, a laptop
  that does not listen) sync through it. It keeps the changes of one until the other takes them.
- **Off-site backup**: with the recovery sheet, a new device restores everything from this node
  alone, even if all the other devices are lost.

## Setup

On the node (same program as everywhere, without any particular configuration):

```sh
nœud$ hlekkrctl join                  # prints a hlekkr://join?… string
```

On a trusted device, adopt the node as **untrusted** while entrusting folders to it:

```sh
portable$ hlekkrctl adopt 'hlekkr://join?…' --trust untrusted --folder docs
```

If `portable` has other accounts, leave the string out: the command then asks for it. As an
argument, it can be read by all of them, and the first who uses it enters the group in place of the
node.

The node learns that it is untrusted from the signed announcement of the group, and immediately
keeps `docs` as an **encrypted vault**: there, `hlekkrctl folder docs` shows the type `vault` and
the number of entries and blocks, without a single file name. Another trusted device of the group
shares it in turn with `hlekkrctl folder share docs <node>`.

On the trusted devices, `hlekkrctl folder docs` lists the nodes that keep the folder, and the
tampering detected, if any.

### A device that was adopted as trusted

A device is trusted unless it is adopted with `--trust untrusted`. To correct that afterwards,
remove it (`hlekkrctl device remove`), renew the keys of the folders it had, and adopt it again as
untrusted. It still has these folders in clear, and nothing of them is exchanged with it: the
warning "dossier resté en clair sur un nœud non fiable" (folder left in clear on an untrusted node)
says so on both sides, and the device does not count among the nodes that keep them, nor on a
recovery sheet. Remove the folder there (`hlekkrctl folder remove docs`): the node keeps it
encrypted from that moment on. Its files stay where they were on that disk: delete them if that
machine must not have them.

If the group had no other device, the node signed the announcement of the one that adopted it, while
it was trusted. The warning "annonce ou révocation d'un nœud non fiable ignorée" (announcement or
revocation by an untrusted node ignored) then appears once there, and once on each device that joins
later. It does not mean that the node lies: clear it with `hlekkrctl dismiss untrusted-statement`.

## What the node sees, and what it does not see

It does not see: the names, the contents, the tree, the folder labels, the keys.

It sees: the identifier of each folder (choose a neutral one: `docs` rather than
`declarations-impots`, tax returns), the number of entries, the size of each file (an encrypted
block is exactly 16 bytes larger than the plaintext block), which files share identical blocks, the
time of the changes, and which device sends them.

It also knows the group, whose announcements and revocations it keeps and relays like any other
device: the identifier, the name, the addresses (local and public), the trust level and the hub flag
of each device, and when each one joined or left. They are written in clear in its `config.toml` and
its `group.json`: give the devices neutral names if the person who has access to that machine must
not learn who uses them.

## What is checked

Every entry and every block that the node sends back is checked by the trusted device before
being used. An altered entry or block, two swapped entries, an old version presented in place
of the new one, an invented deletion: nothing is applied, and the problem "données altérées par
un nœud non fiable" (data tampered with by an untrusted node) appears in `hlekkrctl status`, the
panel and a notification. It stays displayed until `hlekkrctl dismiss vault-tampered`.

The node cannot add or revoke a device either: its statements are ignored and reported. An honest
node signs none while it is untrusted (what it signed before may still be reported, see
[above](#a-device-that-was-adopted-as-trusted)): `hlekkrctl device remove` is refused there, and has
to be done on a trusted device ([after a restore](#remove-the-lost-devices), on the restored one).

What a malicious node **can** do: stop sending anything back, or withhold some changes. Trusted
devices that reach each other directly do not depend on it.

An honest node whose disk loses or damages a block refuses to serve it and shows it as an error
("bloc chiffré abîmé sur le disque de ce nœud": encrypted block damaged on this node's disk). It
asks it again of the trusted devices, and the error goes once it has it. As long as no connected
device has the file, a restore from this node alone would lack it: monitor the state of the node
itself, not only that of the trusted devices. A block is only checked when it is asked for.

## Recovery sheet

The sheet contains the keys of the folders kept by untrusted nodes, the nodes and their
addresses, and a restore secret. With it and **a single** one of these nodes, a new device
restores all these folders exactly as they were.

As long as no sheet covers the current key of a folder kept by a node and lists one of the nodes
that keep it, the warning "fiche de secours à imprimer" (recovery sheet to print) stays displayed.
To produce one, on a trusted device:

```sh
hlekkrctl recovery-sheet --output fiche.txt
```

Print `fiche.txt` (text and QR code), store the sheet offline, then **delete the file**. Whoever
reads the sheet can read the folders: keep it like the key to a safe. The command makes a new file
that only you can read, and refuses a place inside a synchronized folder: the sheet would go to your
other devices, and stay in their trash after you deleted it. Without `--output`, the sheet is shown
in the terminal. After a key renewal (`hlekkrctl rotate-key`), or once the nodes of the sheet have
been replaced by others, the warning comes back: print a new sheet. An old sheet stops working once
the node has forgotten the old key: it then holds nothing that sheet can read, and refuses it.

A node accepts a sheet only once it has heard of it, which takes a moment when it is connected. Made
while all the nodes are off, a sheet opens nothing until one of them has met one of your devices
again: the warning "fiche de secours pas encore reçue par un nœud" (recovery sheet not received by a
node yet) says so until then.

## Restore

On a new device, installed and started, with the sheet retyped or scanned into a file (case,
spaces, line breaks and the text around the sheet, or between its pages, do not matter):

```sh
hlekkrctl restore fiche.txt ~/Restauration
hlekkrctl status                      # "restauration en attente" until a node has accepted it
```

Each folder is restored into `~/Restauration/<label>`, which must be empty or absent: the
restore never writes over files. A second folder of the same name goes into `<label> (2)`. The
files arrive as the node sends them, with their permissions and their dates.

The sheet carries a checksum. A single wrong character is found and put right, and the command
says so; with more mistakes the sheet is refused, and nothing is started. A sheet printed by
version 0.14.4 or before has no checksum: the command says that a wrong character in it goes
unnoticed. If its files do not arrive, compare the text with the paper. If it was wrong, remove the
folders that it added (`hlekkrctl folder remove <folder>`), then restore from the right text: the
wrong keys are left out. The same goes for a folder of yours that has the identifier of one of the
sheet and is not that folder: the restore refuses to touch it until it is removed.

If the restore was cut short, or if a node has lost what it knew of this device, run the same
command again: the folders already there stay where they are, and the sheet is presented to the
nodes again.

"Restauration en attente" (restore pending) names each node that has not accepted the device yet,
and the secret of the sheet stays on the device as long as there is one. For a node that no longer
exists, stop waiting for it (`hlekkrctl dismiss restore-pending --device <node>`) or remove it
(`hlekkrctl device remove`): the restore goes on with the other nodes, but what this one alone kept
does not come back unless the sheet is presented again. For one that moved since the sheet was
printed, give its new address (`hlekkrctl device add <id> --addr <host:port> --trust untrusted`), or
restore with a sheet made since. If all the nodes of the sheet were replaced since it was printed,
declare a present one by hand, in the same way, then share the folders with it (`hlekkrctl folder
share`): the sheet is presented to it as well.

The restored device is trusted by the node only, and only for what the sheet opens: the node
gives it the vaults of the sheet, accepts no new folder from it, and ignores the devices it
announces or removes, and the recovery sheets it makes: until it has joined the group, only the
sheet it was restored from opens the node. To join it, pair it afterwards in the usual way with a
device of the group. If no other device is left, pair it with the node itself, the same way as the
first time (`hlekkrctl join` on the node, `hlekkrctl adopt … --trust untrusted` on the restored
device): the node then treats it as any trusted device, and accepts the devices it pairs later.

Do it before renewing a key. A restored device that renews the key itself goes on with the node, but
no sheet opens the node any more until the two are paired: the former one no longer does, and the
node ignores the one that is made next. When another device renews the key, the node removes the
devices it knows through the former sheet alone: that is how a stolen sheet is made useless. Such a
device then shows "dossier partagé d'un seul côté" (folder shared on one side only), as soon as it
reaches the node, and for as long as that lasts: nothing it does goes to the node any more. Pair it
with a device of the group, which also gives it the new key, or, if there is none left, with the
node.

### Remove the lost devices

The node goes on trusting the devices it had before. One that was lost or stolen still reads and
writes your folders there, and a new key alone does not put it out. The node cannot remove it, and
the restored device does not know it: give this one the full identifier, which the node has.

```sh
nœud$ hlekkrctl --json devices                 # "id" and "name" of each device
neuf$ hlekkrctl device remove <full identifier>
nœud$ hlekkrctl devices                        # the device is no longer listed
```

Pair the restored device with the node first: until then the node ignores what it signs. A removal
made before takes effect with the pairing. Look at the list of the node afterwards: an identifier
copied with a mistake removes nobody, and the restored device cannot tell.

Every folder then asks for a new key, which the lost device must not have: run
`hlekkrctl rotate-key` for each, then print a new recovery sheet. What the lost device already has
stays readable on it.

## Renew a key

`hlekkrctl rotate-key docs` creates a new key, sends it to the connected trusted devices, and
seals everything again for the nodes. The node forgets the old key, along with everything it
encrypted, once a trusted device has found every one of these files again under the new key, in
this version or a later one. From then on every device refuses, from that node, anything sealed
with the old key.

Until then the node keeps the folder twice: it needs as much free room as the folder already takes
there. If its disk fills up on the way, "dossier en erreur" (folder in error) says so on the node
and on the other devices, nothing it holds is lost, and the renewal goes on once there is room. The
old key opens the folder in the meantime.

If something exists only under the old key, for instance the last changes of a device that never
came back, the node keeps it, and so does the old key: "ancienne clé encore ouverte sur un nœud
non fiable" (old key still open on an untrusted node) says how many entries are concerned. A device
leaves aside what comes under the old key once it has had the new one for seven days. If the
device that made these changes is still there, give it the new key (see below): it sends them again.
If it is gone, [restore](#restore) the folder on one more device, from a recovery sheet made after
the renewal: that sheet holds both keys, and what the new device reads with the old one it sends
again under the new one, for everyone.

The number shown is that of the device you read it on. It also counts the files that this device
does not send: those that its own exclusion patterns leave out, even if it has them, those that were
changed on it in a folder it only receives, and those that the others changed or deleted in a folder
it only sends. A single one of them keeps the old key open if no other device sends it. A device
with the new key that has the folder in both directions, without exclusion, settles it by meeting
the node; so does this one once it takes these files again.

Limit: a key passes only between **directly** connected trusted devices. A device that reaches
the group only through the node does not receive the new key; it shows "clé de dossier refusée
par un nœud non fiable" (folder key refused by an untrusted node) when the node has forgotten the
old one. It is enough for it to meet another trusted device once (same local network, or a
trusted hub), or to be given a recovery sheet made after the renewal, with the same command as a new
device: the folder stays where it is, and what it was missing arrives.

## Files on the node

| File | Content |
|---|---|
| `~/.local/state/hlekkr/index/<folder>.db` | sealed entries and their envelopes |
| `~/.local/state/hlekkr/vault/<folder>/blocks/` | encrypted blocks, one file per block |

Removing a vault (`hlekkrctl folder remove <folder>`) deletes neither its entries nor its blocks.
The node does not take it back by itself, although the trusted devices go on sharing it: they say
that the folder is shared on one side only, even while the node is away, and no longer count this
node among those that keep it.
`hlekkrctl folder add <folder>`, or "Dossiers retirés" in `hlekkrctl ui`, takes it back.
Adding it again finds its entries and its blocks, even if this device synchronized the folder itself
in the meantime: the entries of the vault then waited in `index/vault/<folder>.db`.
