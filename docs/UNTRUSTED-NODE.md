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

The node learns that it is untrusted from the signed announcement of the group, and immediately
keeps `docs` as an **encrypted vault**: there, `hlekkrctl folders` shows the folder with type
`vault`, and `hlekkrctl folder docs` the number of entries and blocks, without a single file
name. Another trusted device of the group shares it in turn with
`hlekkrctl folder share docs <node>`.

On the trusted devices, `hlekkrctl folder docs` lists the nodes that keep the folder, and the
tampering detected, if any.

## What the node sees, and what it does not see

It does not see: the names, the contents, the tree, the folder labels, the keys.

It sees: the identifier of each folder (choose a neutral one: `docs` rather than
`declarations-impots`, tax returns), the identifiers of the devices, the number of entries, the
size of each file (an encrypted block is exactly 16 bytes larger than the plaintext block), which
files share identical blocks, the time of the changes, and which device sends them.

## What is checked

Every entry and every block that the node sends back is checked by the trusted device before
being used. An altered entry or block, two swapped entries, an old version presented in place
of the new one, an invented deletion: nothing is applied, and the problem "données altérées par
un nœud non fiable" (data tampered with by an untrusted node) appears in `hlekkrctl status`, the
panel and a notification. It stays displayed until `hlekkrctl dismiss vault-tampered`.

The node cannot add or revoke a device either: its statements are ignored and reported.

What a malicious node **can** do: stop sending anything back, or withhold some changes. Trusted
devices that reach each other directly do not depend on it.

An honest node whose disk damages a block refuses to serve it and shows it as an error
("bloc chiffré abîmé sur le disque de ce nœud": encrypted block damaged on this node's disk):
monitor the state of the node itself, not only that of the trusted devices. The block is not
repaired automatically; a restore from this node alone would not have the affected file.

## Recovery sheet

The sheet contains the keys of the folders kept by untrusted nodes, the nodes and their
addresses, and a restore secret. With it and **a single** one of these nodes, a new device
restores all these folders exactly as they were.

As long as no sheet covers the current key of a folder kept by a node, the warning "fiche de
secours à imprimer" (recovery sheet to print) stays displayed. To produce one, on a trusted
device:

```sh
hlekkrctl recovery-sheet > fiche.txt
```

Print `fiche.txt` (text and QR code), store the sheet offline, then **delete the file**. Whoever
reads the sheet can read the folders: keep it like the key to a safe. After a key renewal
(`hlekkrctl rotate-key`), the warning comes back: print a new sheet. An old sheet stops working
once the node has forgotten the old key: it then holds nothing that sheet can read, and refuses
it.

## Restore

On a new device, installed and started, with the sheet retyped or scanned into a file (case,
spaces and line breaks do not matter):

```sh
hlekkrctl restore fiche.txt ~/Restauration
hlekkrctl status                      # "restauration en attente" until a node has accepted it
```

Each folder is restored into `~/Restauration/<label>`, which must be empty or absent: the
restore never writes over files. The files arrive as the node sends them, with their permissions
and their dates.

The restored device is trusted by the node only, and only for what the sheet opens: the node
gives it the vaults of the sheet, accepts no new folder from it, and ignores the devices it
announces or removes. For it to join the group, pair it afterwards in the usual way with a
device of the group. If no other device is left, pair it with the node itself (`hlekkrctl pair`
on one, `hlekkrctl adopt` on the other): the node then treats it as any trusted device, and
accepts the devices it pairs later. Do it before renewing a key: once the node has forgotten the
keys of the sheet, it removes a device it knows through that sheet alone.

## Renew a key

`hlekkrctl rotate-key docs` creates a new key, sends it to the connected trusted devices, and
seals everything again for the nodes. When no device needs the old one any more, the node
forgets it, along with everything it encrypted. From then on the device that asked for it also
refuses, from that node, anything sealed with the old key.

Limit: a key passes only between **directly** connected trusted devices. A device that reaches
the group only through the node does not receive the new key; it shows "clé de dossier refusée
par un nœud non fiable" (folder key refused by an untrusted node) when the node has forgotten the
old one. It is enough for it to meet another trusted device once (same local network, or a
trusted hub).

## Files on the node

| File | Content |
|---|---|
| `~/.local/state/hlekkr/index/<folder>.db` | sealed entries and their envelopes |
| `~/.local/state/hlekkr/vault/<folder>/blocks/` | encrypted blocks, one file per block |

Removing a vault (`hlekkrctl folder remove <folder>`) deletes neither its entries nor its blocks.
