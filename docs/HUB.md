# Hub node

The hub is an always-on device, reachable from outside: usually a Raspberry Pi at home. Devices
that cannot reach each other directly (a phone on 4G and the home computer, for example) go
through it. It is a full peer: it keeps a copy of each folder shared with it, and each device
syncs with it as with any other.

It is the same program as on a computer, with `hub = true` in its configuration. A hub can be
trusted (the Pi at home, which sees the files in clear) or untrusted (a rented machine, which
sees only encrypted data: `docs/UNTRUSTED-NODE.md`).

## Installation on the Pi (linux/arm64)

On a development machine:

```sh
make build-arm64          # bin/linux-arm64/hlekkrd and hlekkrctl, without cgo
scp bin/linux-arm64/* packaging/hlekkrd.service pi@pi.local:
```

On the Pi:

```sh
sudo install -m755 hlekkrd hlekkrctl /usr/local/bin/
mkdir -p ~/.config/systemd/user
sed 's|/usr/bin/hlekkrd|/usr/local/bin/hlekkrd|' hlekkrd.service > ~/.config/systemd/user/hlekkrd.service
sudo loginctl enable-linger "$USER"     # the service runs without an open session
systemctl --user daemon-reload
systemctl --user enable --now hlekkrd
```

On Arch Linux ARM, `packaging/arch/PKGBUILD` also accepts `aarch64` (Go is then needed on the
Pi).

The Pi has no clock that runs without power: it starts with a wrong date, and gets the right one from
the network (`timedatectl` must say `System clock synchronized: yes`). A date that stays wrong shows on
the other devices as the `clock-skew` problem; it harms no file.

## Configuration

`~/.config/hlekkr/config.toml` on the Pi:

```toml
[device]
name = "pivot"
listen = [":22100"]                       # IPv6 and IPv4, all interfaces
hub = true
public_address = "maison.example.net:22100"
ddns_command = "/home/pi/bin/maj-dns"     # optional, see below
ddns_interval = "10m"
```

- `public_address` is the name (or address) and the port through which the hub is reached from
  outside. The hub announces it to each device when each session opens, and puts it in the
  pairing QR codes (`hub=`). A device first tries the local addresses, then those found on the
  local network, then the public address; a local address that does not answer (phone away from
  home) does not delay the public address by more than 300 ms.
- Changing the file by hand: stop the service, edit, start it again (`docs/CONFIGURATION.md`, which
  lists every setting).

Pairing the Pi: it has neither screen nor camera. From an SSH session, `hlekkrctl join` displays
a QR code in the terminal and a `hlekkr://join?…` string; a member of the group adopts it
(panel, or `hlekkrctl adopt`, which asks for the string: given as an argument, it could be read by
the other accounts of that machine).

## Open the port

A single opening: the chosen TCP port (22100 by default) to the Pi. Nothing else listens.

### IPv4: port forwarding

The home router shares one public IPv4 address among all the devices in the house (NAT). In its
interface, create a TCP forwarding from external port 22100 to the local address of the Pi, port
22100. Give the Pi a fixed local address (static DHCP lease in the home router) so that the
forwarding stays valid.

Address sharing by the provider (CGNAT): if the "WAN" address shown by the home router is in
`100.64.0.0/10`, or if it differs from the one seen from outside, no incoming IPv4 connection is
possible. That leaves IPv6, or a hub outside the home (rented machine, untrusted).

### IPv6: firewall rule

In IPv6, the Pi has its own public address; there is no forwarding, but the firewall of the home
router usually blocks incoming connections. Allow TCP 22100 to the IPv6 address of the Pi.

Take the stable address of the Pi, not a temporary address (privacy extensions):

```sh
ip -6 addr show scope global -temporary
```

The prefix assigned by the provider may change: the DNS record must then follow (dynamic DNS,
below), and so must the home router's rule if it applies to the full address (some home routers
accept a rule on the interface identifier alone).

### DNS name

An `A` record (public IPv4 address of the home router) and an `AAAA` record (IPv6 address of the
Pi) for the same name. Devices try both families.

## Dynamic DNS

`ddns_command` is passed to `/bin/sh -c` when the service starts and then every `ddns_interval`
(10 min by default). No provider is built in: the command is yours, usually a call to the update
URL of your DNS provider. Rules:

- exit code 0 on success; the command must be safe to run again;
- 1 min at most; beyond that, it is stopped, with every program it started, and counts as a failure;
- on failure, the last line of its output is shown in `hlekkrctl status`; two failures in a row
  produce the problem "mise à jour du DNS dynamique en échec" (dynamic DNS update failing).

Example skeleton (update URL and credentials to replace according to the provider):

```sh
#!/bin/sh
set -eu
ip6=$(ip -6 addr show dev eth0 scope global -temporary | awk '/inet6/ { sub("/.*", "", $2); print $2; exit }')
curl -fsS --max-time 30 -u 'IDENTIFIANT:MOT-DE-PASSE' \
  "https://FOURNISSEUR/update?hostname=maison.example.net&myipv6=$ip6"
```

## Check

On the Pi:

```console
$ hlekkrctl status
État : à jour
Appareil : pivot (…)
Dossiers : 2, appareils connectés : 2/3
Pivot : adresse publique maison.example.net:22100
  auto-test : réussi (2026-12-03 22:10:04)
  dernière connexion depuis l'extérieur : 2026-12-03 21:58:31
DNS dynamique : mis à jour (2026-12-03 22:09:58)
```

- **Self-test**: every 10 minutes, the hub connects to its own public address and must find
  itself there. It thus checks the name, the port, and that it is indeed itself that answers
  (and not another device that the forwarding would point to).
- This test, made from inside, does not always follow the path of an outside client: in IPv6,
  the connection to its own address does not cross the firewall of the home router; in IPv4, it
  depends on the ability of the home router to send back inside a connection to its own
  address. **Only a connection coming from outside proves that the port is open**: "dernière
  connexion depuis l'extérieur" (last connection from outside) shows when a known device was last
  connected from a non-local address, now if one is. An IPv6 address of the same /64 network as
  the hub is local.
- The problem "pivot injoignable à son adresse publique" (hub unreachable at its public address)
  appears after two failed self-tests in a row, unless a device is connected from outside, or was
  within the hour.
- To test by hand from outside (phone on 4G with an SSH client, a relative's machine):
  `nc -vz maison.example.net 22100` must answer that the port is open.

Without a screen, the hub is not watched on site: its problems (this one, a missing disk, a file
in error…) also show on the connected trusted devices, in `hlekkrctl status`, the panel and the
phone, under its name, with a desktop notification. Its warnings to clear are cleared from
there: `hlekkrctl dismiss TYPE --source pivot`.

## What someone else sees

The public port is the only exposed surface. A stranger who connects to it:

- does not get a single byte unless they start with the 32-byte preamble, computed from the
  identifier of the hub (`docs/CRYPTO.md` §2): without that identifier, not even the TLS
  handshake; the connection is closed;
- if they know the identifier, they still have to speak TLS 1.3 with the post-quantum hybrid key
  exchange `X25519MLKEM768` (no fallback); with any certificate, they complete the handshake,
  read a self-signed certificate without any name, then get nothing more and are disconnected
  after 10 s: the hub waits for the client to prove its identity before revealing its own;
- a port scan with service detection (`nmap -sV`) sees `unknown`;
- beyond 10 connections from the same address (replenished at one every 2 s) or 4 simultaneous
  handshakes, the connection is closed before any read. The number of connections refused this
  way appears in `hlekkrctl status`.

What they learn nonetheless: that a TCP port is open. Whoever knows the identifier of the hub (a
device of the group, or someone who saw a pairing code) also learns the Ed25519 public key of its
certificate, stable from one restart to the next; the ML-DSA key is never shown before the
client has proven its identity.
