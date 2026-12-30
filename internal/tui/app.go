// Package tui is the command-line client's full-screen interface
// (`hlekkrctl ui`): what the desktop panel's management window does, in a
// terminal, also over SSH on a device without a screen. The state is driven
// by Input, Key and Refresh and drawn by Frame, without a terminal, so that
// tests can play it; term_unix.go connects it to one.
package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"hlekkr/core/api"
	"hlekkr/core/brand"
	"hlekkr/core/config"
	"hlekkr/core/model"
	"hlekkr/core/node"
	"hlekkr/internal/fr"
)

// API is the daemon's local API, as api.Client calls it.
type API interface {
	Do(ctx context.Context, method, path string, body, out any) error
}

type overview struct {
	status  node.Status
	folders []node.FolderStatus
	devices []node.DeviceStatus
}

type entryKind int

const (
	entProblem entryKind = iota
	entFolder
	entNewFolder
	entOffered
	entRemoved
	entDevice
	entAddDevice
)

// entry is a line of the list that can be chosen.
type entry struct {
	kind entryKind
	id   string
}

// option is a choice in a picker.
type option struct {
	value, label, detail string
}

// picker asks for one choice, or several with multi.
type picker struct {
	title, help string
	options     []option
	multi       bool
	chosen      map[string]bool
	cursor      int
	done        func(values []string)
}

// prompt asks for a line of text.
type prompt struct {
	title, help string
	value       []rune
	done        func(string)
}

// confirm asks before something hard to undo.
type confirm struct {
	message, yes string
	done         func()
}

// pairView shows a pairing code until a new device appears or it is
// cancelled.
type pairView struct {
	offer  node.PairingOffer
	before map[string]bool
}

// sheetView shows a recovery sheet just created, to be printed or copied
// out; nothing keeps it once it is closed.
type sheetView struct {
	sheet node.RecoverySheet
}

// App is the interface's state.
type App struct {
	api  API
	now  func() time.Time
	tail func() string

	ov      overview
	online  bool
	late    bool // not online, but there
	loaded  bool
	down    string // why the daemon cannot be reached
	entries []entry
	sel     int
	scroll  int // of the detail, or of what is shown on the whole width
	modal   any
	code    *node.PairingOffer // shown, and neither used nor cancelled yet
	msg     string
	err     string
	quit    bool

	requests int       // sent so far
	busy     bool      // the daemon takes its time to answer one
	answered time.Time // when it answered the last one

	// What Input has seen last.
	at    time.Time
	last  Key
	acted bool // it opened or closed something, or sent a request
	deaf  bool // until the terminal is quiet
}

// New returns the interface for the daemon behind c.
func New(c API, now func() time.Time) *App {
	return &App{api: c, now: now, tail: randomTail}
}

// Quit tells whether the user asked to leave.
func (a *App) Quit() bool { return a.quit }

// patience is how long the daemon may take to answer. For an adoption it gives
// itself a minute, to reach the device: it is the one that says why it cannot.
const (
	patience      = 15 * time.Second
	adoptPatience = 90 * time.Second
)

// do sends a request to the daemon.
func (a *App) do(method, path string, body, out any) error {
	return a.within(patience, method, path, body, out)
}

// within is do with another patience.
func (a *App) within(limit time.Duration, method, path string, body, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	a.requests++
	return inTime(a.api.Do(ctx, method, path, body, out))
}

// errLate is what is said of a daemon that is there, and takes too long.
var errLate = errors.New("Le démon n'a pas répondu à temps.")

// inTime tells a daemon that takes too long from one that is not there.
func inTime(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return errLate
	}
	return err
}

// fetch reads the daemon's state.
func fetch(c API) (o overview, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	if err = c.Do(ctx, "GET", "/status", nil, &o.status); err != nil {
		return o, inTime(err)
	}
	if err = c.Do(ctx, "GET", "/folders", nil, &o.folders); err != nil {
		return o, inTime(err)
	}
	return o, inTime(c.Do(ctx, "GET", "/devices", nil, &o.devices))
}

// Refresh reads the daemon's state again.
func (a *App) Refresh() {
	a.requests++
	a.show(fetch(a.api))
}

// show takes the state read from the daemon.
func (a *App) show(o overview, err error) {
	a.loaded = true
	if err != nil {
		a.online, a.late, a.down = false, errors.Is(err, errLate), err.Error()
		a.ov = overview{}
		a.build()
		return
	}
	a.online, a.down, a.ov = true, "", o
	a.build()
	if pv, ok := a.modal.(*pairView); ok {
		for _, d := range a.ov.devices {
			if !pv.before[d.ID] {
				a.modal, a.code = nil, nil
				a.msg, a.err = fmt.Sprintf("%s appairé.", name(d)), ""
				a.focus(entDevice, d.ID)
				break
			}
		}
	}
}

// build lists the entries again, keeping the one selected.
func (a *App) build() {
	var cur entry
	if a.sel < len(a.entries) {
		cur = a.entries[a.sel]
	}
	var es []entry
	if a.online {
		for _, p := range a.ov.status.Problems {
			es = append(es, entry{entProblem, problemKey(p)})
		}
		for _, f := range a.ov.folders {
			es = append(es, entry{entFolder, f.ID})
		}
		es = append(es, entry{entNewFolder, ""})
		for _, o := range a.ov.status.Offered {
			es = append(es, entry{entOffered, o.ID})
		}
		if a.ov.status.Untrusted {
			for _, o := range a.ov.status.Ignored {
				es = append(es, entry{entRemoved, o.ID})
			}
		}
		for _, d := range a.ov.devices {
			es = append(es, entry{entDevice, d.ID})
		}
		es = append(es, entry{entAddDevice, ""})
	}
	a.entries = es
	if i := slices.Index(es, cur); i >= 0 {
		a.sel = i
	} else if a.sel >= len(es) {
		a.sel = max(0, len(es)-1)
	}
}

func (a *App) focus(kind entryKind, id string) {
	if i := slices.Index(a.entries, entry{kind, id}); i >= 0 {
		a.sel, a.scroll = i, 0
	}
}

func problemKey(p node.Problem) string {
	return strings.Join([]string{p.Kind, p.Folder, p.Device, p.Name, p.Source}, "\x00")
}

func (a *App) current() (entry, bool) {
	if a.sel < len(a.entries) {
		return a.entries[a.sel], true
	}
	return entry{}, false
}

func (a *App) folder(id string) (node.FolderStatus, bool) {
	for _, f := range a.ov.folders {
		if f.ID == id {
			return f, true
		}
	}
	return node.FolderStatus{}, false
}

func (a *App) device(id string) (node.DeviceStatus, bool) {
	for _, d := range a.ov.devices {
		if d.ID == id {
			return d, true
		}
	}
	return node.DeviceStatus{}, false
}

func (a *App) offered(id string) (model.OfferedFolder, bool) {
	for _, o := range a.ov.status.Offered {
		if o.ID == id {
			return o, true
		}
	}
	return model.OfferedFolder{}, false
}

// removed finds a folder that this untrusted node was told to keep no more.
func (a *App) removed(id string) (title string, ok bool) {
	for _, o := range a.ov.status.Ignored {
		if o.ID == id {
			return cmp.Or(o.Label, o.ID), true
		}
	}
	return "", false
}

func (a *App) problem(key string) (node.Problem, bool) {
	for _, p := range a.ov.status.Problems {
		if problemKey(p) == key {
			return p, true
		}
	}
	return node.Problem{}, false
}

// deviceName names a device by its ID: its name if known.
func (a *App) deviceName(id string) string {
	if d, ok := a.device(id); ok {
		return name(d)
	}
	return shortID(id)
}

// call runs one request; ok is said when it succeeds.
func (a *App) call(method, path string, body any, ok string) bool {
	if err := a.do(method, path, body, nil); err != nil {
		a.err, a.msg = err.Error(), ""
		return false
	}
	a.msg, a.err = ok, ""
	a.Refresh()
	return true
}

// ---------------------------------------------------------------- keys

const (
	// typing is the shortest time between two keys that somebody presses.
	typing = 20 * time.Millisecond
	// silence is how long the terminal sends nothing once a text is over.
	silence = 300 * time.Millisecond
)

// Input handles the keys that came together, read at the given time. Not all
// terminals tell what is pasted: keys that nobody types so fast are taken for
// a text. In a prompt they are written, but a line break does not validate it.
// Elsewhere none of them is a command: they are looked at together before the
// first one does anything. When they do not come together the first one may
// act, but nothing that follows it: nobody has seen yet what it did. Keys
// pressed while the daemon was answering are forgotten for the same reason.
func (a *App) Input(keys []Key, at time.Time) {
	if len(keys) == 0 {
		return // the start of a key, whose time is the one of its end
	}
	pause := at.Sub(a.at)
	a.at = at
	switch {
	case at.Before(a.answered):
		a.deaf = true
	case pause >= silence:
		a.deaf = false
	}
	if _, writing := a.modal.(*prompt); !writing && !a.deaf && isText(keys) {
		a.ignoreKeys()
	}
	for i, k := range keys {
		if k.Code == KeyCtrlC {
			a.quit = true
			return
		}
		if a.deaf {
			continue
		}
		_, writing := a.modal.(*prompt)
		fast := i > 0 || pause < typing
		switch {
		case k.Code == KeyPaste:
		case fast && a.acted:
			a.deaf = true
			said := &a.msg
			if a.err != "" {
				said = &a.err
			}
			*said = strings.TrimSpace(*said + " La suite est ignorée : elle arrive trop vite, comme un texte collé.")
			continue
		case fast && !writing && k.text() && a.last.text() && k != a.last:
			a.ignoreKeys()
			continue
		case writing && k.Code == KeyEnter && (fast || len(keys) > 1):
			a.msg, a.err = "Texte collé : Entrée pour valider.", ""
			continue
		}
		modal, requests := a.modal, a.requests
		a.Key(k)
		a.last, a.acted = k, a.modal != modal || a.requests != requests
	}
}

// isText tells whether keys that came in one read are those of a text. A key
// that is held repeats itself.
func isText(keys []Key) bool {
	i := slices.IndexFunc(keys, Key.text)
	return i >= 0 && slices.ContainsFunc(keys[i:], func(k Key) bool { return k.text() && k != keys[i] })
}

// ignoreKeys says that keys are taken for a text, of which none counts until
// the terminal is quiet.
func (a *App) ignoreKeys() {
	a.deaf = true
	a.msg, a.err = "Touches ignorées : elles arrivent ensemble, comme un texte collé.", ""
}

// Key handles one key press.
func (a *App) Key(k Key) {
	switch _, writing := a.modal.(*prompt); {
	case k.Code == KeyCtrlC:
		a.quit = true
		return
	case k.Code == KeyPaste && !writing:
		a.msg, a.err = "Texte collé ignoré : il n'y a rien à remplir ici.", ""
		return
	}
	switch m := a.modal.(type) {
	case *picker:
		a.pickerKey(m, k)
		return
	case *prompt:
		a.promptKey(m, k)
		return
	case *confirm:
		switch {
		case k.Code == KeyRune && (k.Rune == 'o' || k.Rune == 'O' || k.Rune == 'y' || k.Rune == 'Y'):
			a.modal = nil
			m.done()
		case k.Code == KeyEsc || (k.Code == KeyRune && (k.Rune == 'n' || k.Rune == 'N' || k.Rune == 'q')):
			a.modal = nil
		}
		return
	case *pairView:
		if k.Code == KeyEsc || (k.Code == KeyRune && k.Rune == 'q') {
			a.modal, a.scroll = nil, 0
			if a.call("DELETE", "/pairing", nil, "Code annulé.") {
				a.code = nil
			}
			return
		}
		a.scrollKey(k)
		return
	case *sheetView:
		if k.Code == KeyEsc || (k.Code == KeyRune && k.Rune == 'q') {
			a.modal, a.scroll = nil, 0
			a.msg, a.err = "Fiche masquée.", ""
			return
		}
		a.scrollKey(k)
		return
	}

	switch k.Code {
	case KeyUp:
		a.move(-1)
	case KeyDown:
		a.move(1)
	case KeyHome:
		a.move(-len(a.entries))
	case KeyEnd:
		a.move(len(a.entries))
	case KeyPgDn, KeyPgUp:
		a.scrollKey(k)
	case KeyEnter:
		a.enter()
	case KeyEsc:
		a.msg, a.err = "", ""
	case KeyRune:
		switch k.Rune {
		case 'q':
			a.quit = true
		case 'k':
			a.move(-1)
		case 'j':
			a.move(1)
		default:
			a.letter(k.Rune)
		}
	}
}

// page is how many lines, or choices, Page Up and Page Down go through.
const page = 10

// scrollKey scrolls the detail, or what is shown on the whole width; drawing
// it keeps the scroll within the text.
func (a *App) scrollKey(k Key) {
	switch {
	case k.Code == KeyUp || (k.Code == KeyRune && k.Rune == 'k'):
		a.scroll--
	case k.Code == KeyDown || (k.Code == KeyRune && k.Rune == 'j'):
		a.scroll++
	case k.Code == KeyPgUp:
		a.scroll -= page
	case k.Code == KeyPgDn:
		a.scroll += page
	}
	a.scroll = max(a.scroll, 0)
}

func (a *App) move(d int) {
	if len(a.entries) == 0 {
		return
	}
	a.sel = min(max(a.sel+d, 0), len(a.entries)-1)
	a.scroll = 0
	a.msg, a.err = "", ""
}

func (a *App) pickerKey(p *picker, k Key) {
	move := func(d int) { p.cursor = min(max(p.cursor+d, 0), len(p.options)-1) }
	switch {
	case k.Code == KeyEsc:
		a.modal = nil
	case k.Code == KeyUp || (k.Code == KeyRune && k.Rune == 'k'):
		move(-1)
	case k.Code == KeyDown || (k.Code == KeyRune && k.Rune == 'j'):
		move(1)
	case k.Code == KeyPgUp:
		move(-page)
	case k.Code == KeyPgDn:
		move(page)
	case k.Code == KeyHome:
		move(-len(p.options))
	case k.Code == KeyEnd:
		move(len(p.options))
	case p.multi && k.Code == KeyRune && k.Rune == ' ':
		v := p.options[p.cursor].value
		p.chosen[v] = !p.chosen[v]
	case k.Code == KeyEnter:
		var values []string
		if p.multi {
			for _, o := range p.options {
				if p.chosen[o.value] {
					values = append(values, o.value)
				}
			}
		} else {
			values = []string{p.options[p.cursor].value}
		}
		a.modal = nil
		p.done(values)
	}
}

func (a *App) promptKey(p *prompt, k Key) {
	switch k.Code {
	case KeyEsc:
		a.modal = nil
	case KeyEnter:
		a.modal = nil
		p.done(strings.TrimSpace(string(p.value)))
	case KeyBackspace:
		if len(p.value) > 0 {
			p.value = p.value[:len(p.value)-1]
		}
	case KeyCtrlU:
		p.value = nil
	case KeyRune:
		if len(p.value) < maxPrompt {
			p.value = append(p.value, k.Rune)
		}
	case KeyPaste:
		// One line: a string that was cut in two when it was copied is whole
		// again, and nothing in it validates.
		text := []rune(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, k.Text))
		// A path that lacks a part is another path.
		switch {
		case !utf8.ValidString(k.Text):
			a.msg, a.err = "", "Texte collé refusé : il n'est pas en UTF-8."
		case len(p.value)+len(text) > maxPrompt:
			a.msg, a.err = "", "Texte collé refusé : il est trop long."
		default:
			p.value = append(p.value, text...)
		}
	}
}

// maxPrompt is how many characters a prompt takes.
const maxPrompt = 4096

// pick opens a picker; with no option, a multiple choice is done at once
// with none.
func (a *App) pick(p *picker) {
	if len(p.options) == 0 {
		if p.multi {
			p.done(nil)
		}
		return
	}
	if p.multi && p.chosen == nil {
		p.chosen = map[string]bool{}
	}
	a.open(p)
}

func (a *App) ask(title, help, value string, done func(string)) {
	a.open(&prompt{title: title, help: help, value: []rune(value), done: done})
}

func (a *App) confirm(message, yes string, done func()) {
	a.open(&confirm{message: message, yes: yes, done: done})
}

// open shows m from its first line, and no longer what was said before.
func (a *App) open(m any) {
	a.modal, a.scroll = m, 0
	a.msg, a.err = "", ""
}

// enter acts on the entry selected.
func (a *App) enter() {
	e, ok := a.current()
	if !ok {
		return
	}
	switch e.kind {
	case entNewFolder:
		a.newFolder()
	case entAddDevice:
		a.addDevice()
	case entOffered:
		if o, ok := a.offered(e.id); ok {
			a.accept(o)
		}
	case entRemoved:
		if title, ok := a.removed(e.id); ok {
			a.keep(e.id, title)
		}
	case entProblem:
		if p, ok := a.problem(e.id); ok {
			a.solve(p)
		}
	}
}

// letter is a key that acts on the folder or device selected.
func (a *App) letter(r rune) {
	e, ok := a.current()
	if !ok {
		return
	}
	switch e.kind {
	case entFolder:
		if f, ok := a.folder(e.id); ok {
			a.folderKey(f, r)
		}
	case entDevice:
		if d, ok := a.device(e.id); ok {
			a.deviceKey(d, r)
		}
	case entOffered:
		if o, ok := a.offered(e.id); ok && r == 'x' {
			a.ignore(o)
		}
	}
}

// ------------------------------------------------------------- folders

func (a *App) folderKey(f node.FolderStatus, r rune) {
	title := folderTitle(f)
	switch r {
	case 's':
		var opts []option
		for _, d := range a.ov.devices {
			if !slices.Contains(f.Devices, d.ID) {
				opts = append(opts, option{d.ID, name(d), a.deviceMeta(d)})
			}
		}
		if len(opts) == 0 {
			a.msg, a.err = "Ce dossier est déjà partagé avec tous vos appareils.", ""
			return
		}
		a.pick(&picker{title: fmt.Sprintf("Partager « %s » avec", title), help: "Espace coche un appareil, Entrée partage.",
			options: opts, multi: true, done: func(ids []string) {
				for _, id := range ids {
					if !a.call("POST", api.Path("folders", f.ID, "devices"), api.ShareRequest{Device: id},
						fmt.Sprintf("« %s » partagé avec %s.", title, a.deviceName(id))) {
						return
					}
				}
			}})
	case 'u':
		var opts []option
		for _, id := range f.Devices {
			opts = append(opts, option{id, a.deviceName(id), ""})
		}
		if len(opts) == 0 {
			a.msg, a.err = "Ce dossier n'est partagé avec aucun appareil.", ""
			return
		}
		a.pick(&picker{title: fmt.Sprintf("Ne plus partager « %s » avec", title),
			help: "L'appareil garde ses fichiers, mais ne reçoit plus rien de ce dossier.", options: opts,
			done: func(ids []string) {
				a.call("DELETE", api.Path("folders", f.ID, "devices", ids[0]), nil,
					fmt.Sprintf("« %s » n'est plus partagé avec %s.", title, a.deviceName(ids[0])))
			}})
	case 'p':
		if f.Paused {
			a.call("POST", api.Path("folders", f.ID, "resume"), nil, "Dossier repris.")
		} else {
			a.call("POST", api.Path("folders", f.ID, "pause"), nil, "Dossier suspendu.")
		}
	case 'r':
		a.call("POST", api.Path("folders", f.ID, "rescan"), nil, "Rescan demandé.")
	case 'c':
		if len(f.Conflicts) == 0 {
			a.msg, a.err = "Aucun conflit dans ce dossier.", ""
			return
		}
		var opts []option
		for _, c := range f.Conflicts {
			opts = append(opts, option{c, c, ""})
		}
		a.pick(&picker{title: "Conflit à résoudre", options: opts, done: func(v []string) { a.resolve(f.ID, v[0]) }})
	case 'd':
		a.confirmDeletions(f)
	case 'x':
		if a.ov.status.Untrusted && f.Type == "vault" {
			a.confirm(fmt.Sprintf("Ne plus garder « %s » ? Ses copies chiffrées restent sur ce disque, et ce nœud ne le reprend pas de lui-même.",
				title), "ne plus garder", func() {
				a.call("DELETE", api.Path("folders", f.ID), nil, fmt.Sprintf("« %s » n'est plus gardé. Pour le reprendre : « Dossiers retirés ».", title))
			})
			return
		}
		a.confirm(fmt.Sprintf("Arrêter la synchronisation de « %s » ? Ses fichiers restent sur ce disque, et les autres appareils gardent leur copie.",
			title), "arrêter", func() {
			a.call("DELETE", api.Path("folders", f.ID), nil, fmt.Sprintf("« %s » n'est plus synchronisé ; ses fichiers sont conservés.", title))
		})
	}
}

// confirmDeletions applies the deletions that wait, no more than it says.
func (a *App) confirmDeletions(f node.FolderStatus) {
	if f.PendingDeletions == 0 {
		a.msg, a.err = "Aucune suppression en attente.", ""
		return
	}
	if a.ov.status.API < 1 { // it would apply them all
		a.msg, a.err = "", fr.OlderDaemon
		return
	}
	a.confirm(fmt.Sprintf("Appliquer les %d suppressions en attente dans « %s » ? Les fichiers passent par la corbeille du dossier.",
		f.PendingDeletions, folderTitle(f)), "appliquer", func() {
		a.call("POST", api.Path("folders", f.ID, "confirm-deletions"), api.ConfirmRequest{Count: f.PendingDeletions}, "Suppressions confirmées.")
	})
}

// resolve asks which version of a conflict to keep. Of a file that was deleted
// since, the copy is the only one left.
func (a *App) resolve(folder, conflict string) {
	keep := func(v []string) {
		a.call("POST", "/conflicts/resolve", api.ResolveRequest{Folder: folder, Name: conflict, Keep: v[0]}, "Conflit résolu.")
	}
	if f, _ := a.folder(folder); slices.Contains(f.OriginalsGone, conflict) {
		a.confirm(conflict+" : le fichier a été supprimé depuis, il n'en reste que cette copie. La garder, sous le nom du fichier ?",
			"garder la copie", func() { keep([]string{"conflict"}) })
		return
	}
	a.pick(&picker{title: "Garder quelle version ?", help: conflict, options: []option{
		{"original", "l'original", ""},
		{"conflict", "la copie en conflit", ""},
		{"both", "les deux", "la copie est renommée, sans sa marque de conflit"},
	}, done: keep})
}

func (a *App) newFolder() {
	a.ask("Chemin du nouveau dossier", "Par exemple ~/Documents. Pour recevoir un dossier qui existe déjà sur un autre appareil, "+
		"ne le créez pas ici : partagez-le depuis cet appareil, il apparaîtra dans « Dossiers proposés ».", "", func(p string) {
		if p == "" {
			return
		}
		path, err := expand(p)
		if err != nil {
			a.err, a.msg = err.Error(), ""
			return
		}
		a.ask("Nom affiché", path, filepath.Base(path), func(label string) {
			if label == "" {
				label = filepath.Base(path)
			}
			a.pick(&picker{title: "Type de dossier", options: []option{
				{"sendreceive", typeLabel("sendreceive"), "ce qui change ici part, ce qui change ailleurs arrive"},
				{"sendonly", typeLabel("sendonly"), "ce qui change ailleurs n'est pas appliqué ici"},
				{"receiveonly", typeLabel("receiveonly"), "ce qui change ici n'est pas envoyé"},
			}, done: func(t []string) {
				var opts []option
				for _, d := range a.ov.devices {
					opts = append(opts, option{d.ID, name(d), a.deviceMeta(d)})
				}
				a.pick(&picker{title: fmt.Sprintf("Partager « %s » avec", label), help: "Espace coche un appareil, Entrée crée le dossier.",
					options: opts, multi: true, done: func(ids []string) {
						id := newFolderID(label, a.tail())
						req := api.FolderRequest{ID: id, Label: label, Path: path, Type: t[0], Devices: ids}
						if a.call("POST", "/folders", req, fmt.Sprintf("Dossier « %s » créé.", label)) {
							a.focus(entFolder, id)
						}
					}})
			}})
		})
	})
}

func (a *App) accept(o model.OfferedFolder) {
	title := o.Label
	if title == "" {
		title = o.ID
	}
	if a.ov.status.Untrusted {
		a.keep(o.ID, title)
		return
	}
	a.ask(fmt.Sprintf("Où ranger « %s » sur cet ordinateur ?", title), "Proposé par "+a.deviceName(o.Device)+".",
		suggestedPath(o), func(p string) {
			if p == "" {
				return
			}
			path, err := expand(p)
			if err != nil {
				a.err, a.msg = err.Error(), ""
				return
			}
			if a.call("POST", "/folders", api.FolderRequest{ID: o.ID, Path: path}, fmt.Sprintf("« %s » se synchronise dans %s.", title, path)) {
				a.focus(entFolder, o.ID)
			}
		})
}

// keep has this untrusted node keep a folder encrypted, which needs no path:
// one that was removed here finds the copies that it had.
func (a *App) keep(id, title string) {
	if a.call("POST", "/folders", api.FolderRequest{ID: id, Type: "vault"}, fmt.Sprintf("« %s » est gardé ici, chiffré.", title)) {
		a.focus(entFolder, id)
	}
}

// ignore stops proposing a folder, after asking: only the command line
// accepts it afterwards, but on an untrusted node, which lists it.
func (a *App) ignore(o model.OfferedFolder) {
	title := o.Label
	if title == "" {
		title = o.ID
	}
	after := fmt.Sprintf("%s folder add %s CHEMIN", brand.CLIName, o.ID)
	if a.ov.status.Untrusted {
		after = "« Dossiers retirés »"
	}
	a.confirm(fmt.Sprintf("Ne plus proposer « %s » ? Pour l'accepter ensuite : %s.", title, after),
		"Ignorer", func() {
			a.call("POST", api.Path("offered", o.ID, "ignore"), nil, fmt.Sprintf("« %s » n'est plus proposé.", title))
		})
}

// ------------------------------------------------------------- devices

func (a *App) deviceKey(d node.DeviceStatus, r rune) {
	who := name(d)
	switch r {
	case 's':
		var opts []option
		for _, f := range a.ov.folders {
			if !slices.Contains(f.Devices, d.ID) && f.Type != "vault" {
				opts = append(opts, option{f.ID, folderTitle(f), f.Path})
			}
		}
		if len(opts) == 0 {
			a.msg, a.err = "Aucun autre dossier à lui partager.", ""
			return
		}
		a.pick(&picker{title: fmt.Sprintf("Partager avec %s", who), help: "Espace coche un dossier, Entrée partage.",
			options: opts, multi: true, done: func(ids []string) {
				for _, id := range ids {
					f, _ := a.folder(id)
					if !a.call("POST", api.Path("folders", id, "devices"), api.ShareRequest{Device: d.ID},
						fmt.Sprintf("« %s » partagé avec %s.", folderTitle(f), who)) {
						return
					}
				}
			}})
	case 'u':
		var opts []option
		for _, f := range a.ov.folders {
			if slices.Contains(f.Devices, d.ID) {
				opts = append(opts, option{f.ID, folderTitle(f), f.Path})
			}
		}
		if len(opts) == 0 {
			a.msg, a.err = "Aucun dossier partagé avec cet appareil.", ""
			return
		}
		a.pick(&picker{title: fmt.Sprintf("Ne plus partager avec %s", who),
			help: "L'appareil garde ses fichiers, mais ne reçoit plus rien de ce dossier.", options: opts,
			done: func(ids []string) {
				f, _ := a.folder(ids[0])
				a.call("DELETE", api.Path("folders", ids[0], "devices", d.ID), nil,
					fmt.Sprintf("« %s » n'est plus partagé avec %s.", folderTitle(f), who))
			}})
	case 'x':
		question := fmt.Sprintf("Retirer %s du groupe ? Tous vos appareils l'oublient. Pour le reprendre, il faudra l'appairer de nouveau.", who)
		if why := fr.HereOnly(a.ov.status, d.ID); why != "" {
			question = fmt.Sprintf("Retirer %s d'ici ? %s", who, why)
		}
		a.confirm(question, "retirer", func() {
			if !a.call("DELETE", api.Path("devices", d.ID), nil, fmt.Sprintf("%s est retiré du groupe.", who)) {
				return
			}
			// The daemon says it again after a removal, had the user dismissed it.
			if why := fr.HereOnly(a.ov.status, d.ID); why != "" {
				a.msg = fmt.Sprintf("%s est retiré d'ici seulement. %s", who, why)
			}
		})
	}
}

func (a *App) addDevice() {
	a.pick(&picker{title: "Ajouter un appareil", options: []option{
		{"pair", "Montrer un code", "à scanner ou coller sur un téléphone ou un ordinateur"},
		{"adopt", "Adopter un appareil sans écran", "avec la chaîne qu'affiche « " + brand.CLIName + " join » sur lui"},
	}, done: func(how []string) {
		a.pick(&picker{title: "Confiance", options: []option{
			{"trusted", "De confiance", "il voit les fichiers des dossiers partagés, et peut ajouter des appareils"},
			{"untrusted", "Nœud non fiable", "il garde une copie chiffrée des dossiers partagés, sans pouvoir la lire"},
		}, done: func(trust []string) {
			var opts []option
			for _, f := range a.ov.folders {
				if f.Type != "vault" {
					opts = append(opts, option{f.ID, folderTitle(f), f.Path})
				}
			}
			a.pick(&picker{title: "Dossiers à lui partager", help: "Espace coche un dossier, Entrée continue.", options: opts, multi: true,
				done: func(folders []string) {
					if how[0] == "adopt" {
						a.adopt(trust[0], folders)
					} else {
						a.showCode(trust[0], folders)
					}
				}})
		}})
	}})
}

func (a *App) showCode(trust string, folders []string) {
	var offer node.PairingOffer
	if err := a.do("POST", "/pairing", api.PairingRequest{Kind: "pair", Trust: trust, Folders: folders}, &offer); err != nil {
		a.err, a.msg = err.Error(), ""
		return
	}
	before := map[string]bool{}
	for _, d := range a.ov.devices {
		before[d.ID] = true
	}
	a.open(&pairView{offer: offer, before: before})
	a.code = &offer
}

// joinPrefix starts the string a device without a screen shows.
var joinPrefix = brand.URLScheme + "://join?"

func (a *App) adopt(trust string, folders []string) {
	a.ask("Chaîne affichée par l'appareil", "Sur l'appareil sans écran : "+brand.CLIName+" join.", "", func(s string) {
		if s == "" {
			return
		}
		if !strings.HasPrefix(s, joinPrefix) || strings.ContainsFunc(s, unicode.IsSpace) {
			a.err, a.msg = "Ce texte n'est pas une chaîne d'adoption ("+joinPrefix+"…).", ""
			return
		}
		var res node.PairResult
		if err := a.within(adoptPatience, "POST", "/pairing/adopt", api.PairingUseRequest{Payload: s, Trust: trust, Folders: folders}, &res); err != nil {
			a.err, a.msg = err.Error(), ""
			return
		}
		a.msg, a.err = fmt.Sprintf("%s adopté.", res.Name), ""
		a.Refresh()
		a.focus(entDevice, res.Device)
	})
}

// ------------------------------------------------------------ problems

func (a *App) solve(p node.Problem) {
	switch {
	case p.Action == "confirm-deletions":
		f, _ := a.folder(p.Folder)
		a.confirmDeletions(f)
	case p.Action == "rescan" || (p.Kind == "root-missing" && p.Action == "" && p.Source == ""):
		a.call("POST", api.Path("folders", p.Folder, "rescan"), nil, "Rescan demandé.")
	case p.Action == "rotate-key":
		a.call("POST", api.Path("folders", p.Folder, "rotate-key"), nil, "Clé du dossier renouvelée.")
	case p.Action == "resolve-conflict":
		a.resolve(p.Folder, p.Name)
	case givesUpNode(p):
		who := a.deviceName(p.Device)
		a.confirm("Ne plus attendre "+who+" ? "+fr.GiveUpNode, "ne plus l'attendre", func() {
			a.call("POST", "/problems/dismiss", api.DismissRequest{Kind: p.Kind, Device: p.Device, Source: p.Source}, who+" n'est plus attendu.")
		})
	case p.Action == "dismiss":
		a.call("POST", "/problems/dismiss", api.DismissRequest{Kind: p.Kind, Folder: p.Folder, Device: p.Device, Source: p.Source},
			"Avertissement effacé.")
	case p.Action == "recovery-sheet":
		a.confirm("Créer une fiche de secours ? Elle s'affiche ici pour être imprimée ou recopiée ; qui la lit peut lire les dossiers gardés par un nœud non fiable. "+
			fr.NoSheet, "créer la fiche", a.showSheet)
	}
}

// givesUpNode tells whether dealing with a problem is to wait no more for a
// node of a restoration. A daemon of version 0.14.4 calls that dismissing it,
// like a warning that was read.
func givesUpNode(p node.Problem) bool {
	return p.Action == "give-up-node" || p.Kind == "restore-pending" && p.Action == "dismiss"
}

// showSheet creates a recovery sheet and shows it, on the whole width.
func (a *App) showSheet() {
	var sheet node.RecoverySheet
	if err := a.do("POST", "/recovery-sheet", nil, &sheet); err != nil {
		a.err, a.msg = err.Error(), ""
		return
	}
	a.open(&sheetView{sheet: sheet})
	a.Refresh()
}

// problemAction says what Enter does on a problem, or "".
func problemAction(p node.Problem) string {
	switch {
	case p.Action == "confirm-deletions":
		return "confirmer les suppressions"
	case p.Action == "rescan" || (p.Kind == "root-missing" && p.Action == "" && p.Source == ""):
		return "rescanner"
	case p.Action == "rotate-key":
		return "renouveler la clé du dossier"
	case p.Action == "resolve-conflict" && p.OriginalGone:
		return "garder la copie"
	case p.Action == "resolve-conflict":
		return "choisir la version à garder"
	case givesUpNode(p):
		return "ne plus attendre ce nœud"
	case p.Action == "dismiss":
		return "effacer l'avertissement"
	case p.Action == "recovery-sheet":
		return "créer la fiche de secours"
	}
	return ""
}

// ------------------------------------------------------------- helpers

func name(d node.DeviceStatus) string {
	if d.Name != "" {
		return d.Name
	}
	return shortID(d.ID)
}

func shortID(id string) string {
	if len(id) > 7 {
		return id[:7]
	}
	return id
}

func folderTitle(f node.FolderStatus) string {
	if f.Label != "" {
		return f.Label
	}
	return f.ID
}

// suggestedPath is where an offered folder goes unless the user says
// otherwise: under the home folder, named after its label. The label comes
// from another device: no separator, and no leading dot, so that ".." does
// not lead out of the home folder (Model.suggestedPath in the panel).
func suggestedPath(o model.OfferedFolder) string {
	name := o.Label
	if name == "" {
		name = o.ID
	}
	name = strings.TrimLeft(strings.TrimSpace(strings.NewReplacer("/", "-", "\x00", "-").Replace(name)), ".")
	if name == "" {
		name = "Sync"
	}
	return "~/" + name
}

// expand makes a typed path absolute, "~/" included (config.ExpandPath).
func expand(p string) (string, error) {
	if !strings.HasPrefix(p, "~") && !filepath.IsAbs(p) {
		abs, err := filepath.Abs(p)
		if err != nil {
			return "", err
		}
		p = abs
	}
	return config.ExpandPath(p)
}

// newFolderID makes a folder ID from its name (config.ValidFolderID) and a
// random tail, as the panel and the phone do: two devices that create
// "Documents" must not get the same folder by accident.
func newFolderID(label, tail string) string {
	var sb strings.Builder
	dash := false
	for _, r := range norm.NFD.String(strings.ToLower(label)) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			sb.WriteRune(r)
			dash = false
		case unicode.Is(unicode.Mn, r):
		default:
			if !dash && sb.Len() > 0 {
				sb.WriteByte('-')
				dash = true
			}
		}
		if sb.Len() >= 40 {
			break
		}
	}
	base := strings.Trim(sb.String(), "-")
	if base == "" {
		base = "folder"
	}
	return base + "-" + tail
}

func randomTail() string {
	const chars = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 5)
	for i := range b {
		b[i] = chars[rand.IntN(len(chars))]
	}
	return string(b)
}
