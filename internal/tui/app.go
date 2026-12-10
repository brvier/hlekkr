// Package tui is the command-line client's full-screen interface
// (`hlekkrctl ui`): what the desktop panel's management window does, in a
// terminal, also over SSH on a device without a screen. The state is driven
// by Key and Refresh and drawn by Frame, without a terminal, so that tests
// can play it; term.go connects it to one.
package tui

import (
	"context"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"hlekkr/core/api"
	"hlekkr/core/brand"
	"hlekkr/core/config"
	"hlekkr/core/model"
	"hlekkr/core/node"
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
	loaded  bool
	down    string // why the daemon cannot be reached
	entries []entry
	sel     int
	scroll  int
	modal   any
	msg     string
	err     string
	quit    bool
}

// New returns the interface for the daemon behind c.
func New(c API, now func() time.Time) *App {
	return &App{api: c, now: now, tail: randomTail}
}

// Quit tells whether the user asked to leave.
func (a *App) Quit() bool { return a.quit }

func (a *App) ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 15*time.Second)
}

// Refresh reads the daemon's state again.
func (a *App) Refresh() {
	ctx, cancel := a.ctx()
	defer cancel()
	var o overview
	err := a.api.Do(ctx, "GET", "/status", nil, &o.status)
	if err == nil {
		err = a.api.Do(ctx, "GET", "/folders", nil, &o.folders)
	}
	if err == nil {
		err = a.api.Do(ctx, "GET", "/devices", nil, &o.devices)
	}
	a.loaded = true
	if err != nil {
		a.online, a.down = false, err.Error()
		a.ov = overview{}
		a.build()
		return
	}
	a.online, a.down, a.ov = true, "", o
	a.build()
	if pv, ok := a.modal.(*pairView); ok {
		for _, d := range a.ov.devices {
			if !pv.before[d.ID] {
				a.modal = nil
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
	ctx, cancel := a.ctx()
	defer cancel()
	if err := a.api.Do(ctx, method, path, body, nil); err != nil {
		a.err, a.msg = err.Error(), ""
		return false
	}
	a.msg, a.err = ok, ""
	a.Refresh()
	return true
}

// ---------------------------------------------------------------- keys

// Key handles one key press.
func (a *App) Key(k Key) {
	if k.Code == KeyCtrlC {
		a.quit = true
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
		switch {
		case k.Code == KeyEsc || (k.Code == KeyRune && k.Rune == 'q'):
			a.modal, a.scroll = nil, 0
			a.call("DELETE", "/pairing", nil, "Code annulé.")
		case k.Code == KeyUp || (k.Code == KeyRune && k.Rune == 'k'):
			a.scroll = max(0, a.scroll-1)
		case k.Code == KeyDown || (k.Code == KeyRune && k.Rune == 'j'):
			a.scroll++
		case k.Code == KeyPgUp:
			a.scroll = max(0, a.scroll-10)
		case k.Code == KeyPgDn:
			a.scroll += 10
		}
		return
	case *sheetView:
		switch {
		case k.Code == KeyEsc || (k.Code == KeyRune && k.Rune == 'q'):
			a.modal, a.scroll = nil, 0
			a.msg, a.err = "Fiche masquée.", ""
		case k.Code == KeyUp || (k.Code == KeyRune && k.Rune == 'k'):
			a.scroll = max(0, a.scroll-1)
		case k.Code == KeyDown || (k.Code == KeyRune && k.Rune == 'j'):
			a.scroll++
		case k.Code == KeyPgUp:
			a.scroll = max(0, a.scroll-10)
		case k.Code == KeyPgDn:
			a.scroll += 10
		}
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
	case KeyPgDn:
		a.scroll += 10
	case KeyPgUp:
		a.scroll = max(0, a.scroll-10)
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

func (a *App) move(d int) {
	if len(a.entries) == 0 {
		return
	}
	a.sel = min(max(a.sel+d, 0), len(a.entries)-1)
	a.scroll = 0
	a.msg, a.err = "", ""
}

func (a *App) pickerKey(p *picker, k Key) {
	switch {
	case k.Code == KeyEsc:
		a.modal = nil
	case k.Code == KeyUp || (k.Code == KeyRune && k.Rune == 'k'):
		p.cursor = max(p.cursor-1, 0)
	case k.Code == KeyDown || (k.Code == KeyRune && k.Rune == 'j'):
		p.cursor = min(p.cursor+1, len(p.options)-1)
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
		if len(p.value) < 4096 {
			p.value = append(p.value, k.Rune)
		}
	}
}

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
	a.modal = p
}

func (a *App) ask(title, help, value string, done func(string)) {
	a.modal = &prompt{title: title, help: help, value: []rune(value), done: done}
}

func (a *App) confirm(message, yes string, done func()) {
	a.modal = &confirm{message: message, yes: yes, done: done}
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
					if !a.call("POST", "/folders/"+f.ID+"/devices", api.ShareRequest{Device: id},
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
				a.call("DELETE", "/folders/"+f.ID+"/devices/"+ids[0], nil,
					fmt.Sprintf("« %s » n'est plus partagé avec %s.", title, a.deviceName(ids[0])))
			}})
	case 'p':
		if f.Paused {
			a.call("POST", "/folders/"+f.ID+"/resume", nil, "Dossier repris.")
		} else {
			a.call("POST", "/folders/"+f.ID+"/pause", nil, "Dossier suspendu.")
		}
	case 'r':
		a.call("POST", "/folders/"+f.ID+"/rescan", nil, "Rescan demandé.")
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
		if f.PendingDeletions == 0 {
			a.msg, a.err = "Aucune suppression en attente.", ""
			return
		}
		a.confirm(fmt.Sprintf("Appliquer les %d suppressions en attente dans « %s » ? Les fichiers passent par la corbeille du dossier.",
			f.PendingDeletions, title), "appliquer", func() {
			a.call("POST", "/folders/"+f.ID+"/confirm-deletions", nil, "Suppressions confirmées.")
		})
	case 'x':
		a.confirm(fmt.Sprintf("Arrêter la synchronisation de « %s » ? Ses fichiers restent sur ce disque, et les autres appareils gardent leur copie.",
			title), "arrêter", func() {
			a.call("DELETE", "/folders/"+f.ID, nil, fmt.Sprintf("« %s » n'est plus synchronisé ; ses fichiers sont conservés.", title))
		})
	}
}

func (a *App) resolve(folder, conflict string) {
	a.pick(&picker{title: "Garder quelle version ?", help: conflict, options: []option{
		{"original", "l'original", ""},
		{"conflict", "la copie en conflit", ""},
		{"both", "les deux", "la copie garde son nom"},
	}, done: func(v []string) {
		a.call("POST", "/conflicts/resolve", api.ResolveRequest{Folder: folder, Name: conflict, Keep: v[0]}, "Conflit résolu.")
	}})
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

// ignore stops proposing a folder, after asking: only the command line
// accepts it afterwards.
func (a *App) ignore(o model.OfferedFolder) {
	title := o.Label
	if title == "" {
		title = o.ID
	}
	a.confirm(fmt.Sprintf("Ne plus proposer « %s » ? Pour l'accepter ensuite : %s folder add %s CHEMIN.", title, brand.CLIName, o.ID),
		"Ignorer", func() {
			a.call("POST", "/offered/"+o.ID+"/ignore", nil, fmt.Sprintf("« %s » n'est plus proposé.", title))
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
					if !a.call("POST", "/folders/"+id+"/devices", api.ShareRequest{Device: d.ID},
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
				a.call("DELETE", "/folders/"+ids[0]+"/devices/"+d.ID, nil,
					fmt.Sprintf("« %s » n'est plus partagé avec %s.", folderTitle(f), who))
			}})
	case 'x':
		a.confirm(fmt.Sprintf("Retirer %s du groupe ? Tous vos appareils l'oublient. Pour le reprendre, il faudra l'appairer de nouveau.", who),
			"retirer", func() {
				a.call("DELETE", "/devices/"+d.ID, nil, fmt.Sprintf("%s est retiré du groupe.", who))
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
	ctx, cancel := a.ctx()
	defer cancel()
	var offer node.PairingOffer
	if err := a.api.Do(ctx, "POST", "/pairing", api.PairingRequest{Kind: "pair", Trust: trust, Folders: folders}, &offer); err != nil {
		a.err, a.msg = err.Error(), ""
		return
	}
	before := map[string]bool{}
	for _, d := range a.ov.devices {
		before[d.ID] = true
	}
	a.modal, a.scroll = &pairView{offer: offer, before: before}, 0
	a.msg, a.err = "", ""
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
		ctx, cancel := a.ctx()
		defer cancel()
		var res node.PairResult
		if err := a.api.Do(ctx, "POST", "/pairing/adopt", api.PairingUseRequest{Payload: s, Trust: trust, Folders: folders}, &res); err != nil {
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
		a.confirm(fmt.Sprintf("Appliquer les suppressions en attente dans %s ? Les fichiers passent par la corbeille du dossier.", p.Folder),
			"appliquer", func() { a.call("POST", "/folders/"+p.Folder+"/confirm-deletions", nil, "Suppressions confirmées.") })
	case p.Action == "rescan" || (p.Kind == "root-missing" && p.Action == "" && p.Source == ""):
		a.call("POST", "/folders/"+p.Folder+"/rescan", nil, "Rescan demandé.")
	case p.Action == "rotate-key":
		a.call("POST", "/folders/"+p.Folder+"/rotate-key", nil, "Clé du dossier renouvelée.")
	case p.Action == "resolve-conflict":
		a.resolve(p.Folder, p.Name)
	case p.Action == "dismiss":
		a.call("POST", "/problems/dismiss", api.DismissRequest{Kind: p.Kind, Folder: p.Folder, Device: p.Device, Source: p.Source},
			"Avertissement effacé.")
	case p.Action == "recovery-sheet":
		a.confirm("Créer une fiche de secours ? Elle s'affiche ici pour être imprimée ou recopiée ; qui la lit peut lire les dossiers gardés par un nœud non fiable.",
			"créer la fiche", a.showSheet)
	}
}

// showSheet creates a recovery sheet and shows it, on the whole width.
func (a *App) showSheet() {
	ctx, cancel := a.ctx()
	defer cancel()
	var sheet node.RecoverySheet
	if err := a.api.Do(ctx, "POST", "/recovery-sheet", nil, &sheet); err != nil {
		a.err, a.msg = err.Error(), ""
		return
	}
	a.modal, a.scroll = &sheetView{sheet: sheet}, 0
	a.msg, a.err = "", ""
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
	case p.Action == "resolve-conflict":
		return "choisir la version à garder"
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
