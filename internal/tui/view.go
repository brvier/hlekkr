package tui

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/node"
	"hlekkr/core/vault"
	"hlekkr/internal/fr"
	"hlekkr/internal/safe"
)

// Frame draws the whole screen, w columns by h lines, from the top left
// corner.
func (a *App) Frame(w, h int) string {
	if w <= 0 || h <= 0 {
		return ""
	}
	var rows []row
	if w < 40 || h < 10 {
		rows = []row{line("Fenêtre trop petite.", 0)}
		for len(rows) < h {
			rows = append(rows, row{})
		}
	} else {
		rows = a.layout(w, h)
	}
	var sb strings.Builder
	sb.WriteString("\x1b[?2026h\x1b[H")
	for i, r := range rows[:h] {
		if i > 0 {
			sb.WriteString("\r\n")
		}
		sb.WriteString(r.render(w))
	}
	sb.WriteString("\x1b[?2026l")
	return sb.String()
}

func (a *App) layout(w, h int) []row {
	rows := []row{a.header()}
	body := h - 3
	if pv, ok := a.modal.(*pairView); ok {
		// The code needs the whole width.
		rows = append(rows, a.scrolled(a.pairRows(pv, w), body)...)
	} else if sv, ok := a.modal.(*sheetView); ok {
		rows = append(rows, a.scrolled(sheetRows(sv, w), body)...)
	} else {
		lw := min(max(w/3, 24), 40)
		left := a.listRows(body, lw)
		var right []row
		switch m := a.modal.(type) {
		case *picker:
			// The choice made by Enter is always on the screen.
			opts, first, last := pickerRows(m, w-lw-3)
			right = fit(opts, body, min(max(last-body+2, 0), first))
		case *prompt:
			// So is what is typed, at the end.
			ask := promptRows(m, w-lw-3)
			right = fit(ask, body, len(ask))
		default:
			right = a.scrolled(a.detailRows(w-lw-3), body)
		}
		for i := range body {
			r := row{spans: append([]span{}, padTo(left[i], lw)...)}
			r = r.add(" │ ", dim)
			r.spans = append(r.spans, right[i].spans...)
			r.fill = right[i].fill
			rows = append(rows, r)
		}
	}
	switch {
	case a.err != "":
		rows = append(rows, line(" "+a.err, red))
	case a.msg != "":
		rows = append(rows, line(" "+a.msg, green))
	default:
		rows = append(rows, row{})
	}
	rows = append(rows, line(" "+a.hints(), dim))
	return rows
}

// scrolled takes the h rows to show of rows, and keeps the scroll within
// them: Page Up moves at once after any number of Page Down.
func (a *App) scrolled(rows []row, h int) []row {
	a.scroll = min(a.scroll, max(len(rows)-h, 0))
	return fit(rows, h, a.scroll)
}

// fit takes h rows from rows, starting at scroll, padded with empty ones.
func fit(rows []row, h, scroll int) []row {
	scroll = min(scroll, max(len(rows)-h, 0))
	out := rows[scroll:]
	if len(out) > h {
		out = out[:h]
	}
	for len(out) < h {
		out = append(out, row{})
	}
	return out
}

// padTo cuts or pads r to exactly w columns, as spans: the left column.
// Too long, it ends with an ellipsis, as render does.
func padTo(r row, w int) []span {
	total := 0
	for _, sp := range r.spans {
		total += textWidth(sp.text)
	}
	limit := w
	if total > w {
		limit = w - 1
	}
	var out []span
	used := 0
spans:
	for _, sp := range r.spans {
		var sb strings.Builder
		for _, c := range sp.text {
			cw := runeWidth(safe.Rune(c))
			if used+cw > limit {
				out = append(out, span{sb.String(), sp.st})
				break spans
			}
			sb.WriteRune(c)
			used += cw
		}
		out = append(out, span{sb.String(), sp.st})
	}
	if total > w && w > 0 {
		out = append(out, span{"…", out[len(out)-1].st})
		used++
	}
	if used < w {
		out = append(out, span{strings.Repeat(" ", w-used), r.fill})
	}
	return out
}

func (a *App) header() row {
	r := line(" "+brand.DisplayName, bold|reverse)
	r.fill = reverse
	if !a.loaded {
		return r.add(" "+brand.Version+" · en attente du démon", reverse)
	}
	if !a.online {
		state := "démon injoignable"
		if a.late {
			state = "le démon tarde à répondre"
		}
		return r.add(" "+brand.Version+" · "+state, reverse)
	}
	st := a.ov.status
	if st.Version != "" {
		r = r.add(" "+st.Version, reverse)
	}
	if s := fr.RestartDaemon(st.Version); s != "" {
		r = r.add(" ("+s+")", bold|reverse)
	}
	r = r.add(" · "+st.Name+" · "+fr.Label(fr.State, st.State), reverse)
	if n := node.CountProblems(st.Problems); n > 0 {
		r = r.add(fmt.Sprintf(" · %d problème%s", n, plural(n)), reverse)
	}
	return r.add(fmt.Sprintf(" · %d/%d appareil%s connecté%s", st.Connected, st.Devices, plural(st.Devices), plural(st.Devices)), reverse)
}

func plural(n int) string {
	if n > 1 {
		return "s"
	}
	return ""
}

// hints are the keys that mean something now.
func (a *App) hints() string {
	if a.busy {
		return "En attente du démon… · Ctrl-C quitter"
	}
	switch m := a.modal.(type) {
	case *picker:
		if m.multi {
			return "↑↓ choisir · Espace cocher · Entrée valider · Échap annuler"
		}
		return "↑↓ choisir · Entrée valider · Échap annuler"
	case *prompt:
		return "Entrée valider · Échap annuler · Ctrl-U effacer"
	case *confirm:
		return "o " + m.yes + " · Échap annuler"
	case *pairView:
		return "↑↓ faire défiler · Échap annuler le code"
	case *sheetView:
		return "↑↓ faire défiler · Échap masquer la fiche"
	}
	e, ok := a.current()
	if !ok {
		return "q quitter"
	}
	switch e.kind {
	case entFolder:
		f, _ := a.folder(e.id)
		h := "s partager · u retirer un partage · "
		if f.Paused {
			h += "p reprendre"
		} else {
			h += "p suspendre"
		}
		h += " · r rescanner · x arrêter"
		if len(f.Conflicts) > 0 {
			h += " · c conflits"
		}
		if f.PendingDeletions > 0 {
			h += " · d suppressions"
		}
		return h + " · q quitter"
	case entDevice:
		from := "du groupe"
		if fr.HereOnly(a.ov.status, e.id) != "" {
			from = "d'ici"
		}
		return "s lui partager · u lui retirer · x retirer " + from + " · q quitter"
	case entOffered:
		if a.ov.status.Untrusted {
			return "Entrée garder ici · x ignorer · q quitter"
		}
		return "Entrée synchroniser ici · x ignorer · q quitter"
	case entRemoved:
		return "Entrée garder de nouveau · q quitter"
	case entNewFolder:
		return "Entrée créer un dossier · q quitter"
	case entAddDevice:
		return "Entrée ajouter un appareil · q quitter"
	case entProblem:
		if p, ok := a.problem(e.id); ok && problemAction(p) != "" {
			return "Entrée " + problemAction(p) + " · q quitter"
		}
	}
	return "↑↓ choisir · q quitter"
}

// ---------------------------------------------------------------- list

func section(k entryKind) string {
	switch k {
	case entProblem:
		return "Problèmes"
	case entFolder, entNewFolder:
		return "Dossiers"
	case entOffered:
		return "Dossiers proposés"
	case entRemoved:
		return "Dossiers retirés"
	}
	return "Appareils"
}

// startDaemon is the command that starts the daemon with the session
// (README.md).
func startDaemon(goos string) string {
	if goos == "darwin" {
		return "launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/fr.rvier." + brand.DaemonName + ".plist"
	}
	return "systemctl --user enable --now " + brand.DaemonName
}

// listRows is the left column, scrolled so that the selection shows.
func (a *App) listRows(h, w int) []row {
	if !a.online {
		var rows []row
		text := "Le démon ne répond pas. Le démarrer : " + startDaemon(runtime.GOOS)
		if a.late {
			text = "Le démon est en marche, mais tarde à répondre. La liste reviendra avec sa réponse."
		}
		if a.loaded {
			for _, l := range wrap(text, w-1) {
				rows = append(rows, line(" "+l, dim))
			}
		}
		return fit(rows, h, 0)
	}
	var rows []row
	selRow := 0
	last := ""
	for i, e := range a.entries {
		if s := section(e.kind); s != last {
			if last != "" {
				rows = append(rows, row{})
			}
			rows = append(rows, line(" "+s, bold))
			last = s
		}
		r := a.entryRow(e)
		if i == a.sel {
			selRow = len(rows)
			for j := range r.spans {
				r.spans[j].st |= reverse
			}
			r.fill = reverse
		}
		rows = append(rows, r)
	}
	return fit(rows, h, max(selRow-h+2, 0))
}

func (a *App) entryRow(e entry) row {
	switch e.kind {
	case entProblem:
		p, _ := a.problem(e.id)
		st := style(0)
		if p.Level == "error" {
			st = red
		}
		return line("  ! "+fr.Label(fr.Problem, p.Kind), st).add(where(p, a), dim)
	case entFolder:
		f, _ := a.folder(e.id)
		r := line("  "+folderTitle(f), 0).add(" · "+a.folderState(f), dim)
		if n := f.ReceiveOnlyChanges; n > 0 {
			r = r.add(" · "+fr.NotSent(n), dim)
		}
		return r
	case entNewFolder:
		return line("  + Nouveau dossier", dim)
	case entOffered:
		o, _ := a.offered(e.id)
		t := o.Label
		if t == "" {
			t = o.ID
		}
		return line("  "+t, 0).add(" · de "+a.deviceName(o.Device), dim)
	case entRemoved:
		title, _ := a.removed(e.id)
		return line("  "+title, 0).add(" · n'est plus gardé ici", dim)
	case entDevice:
		d, _ := a.device(e.id)
		if d.Connected {
			return line("  ● ", green).add(name(d), 0)
		}
		return line("  ○ ", dim).add(name(d), 0)
	}
	return line("  + Ajouter un appareil", dim)
}

func where(p node.Problem, a *App) string {
	switch {
	case p.Name != "":
		return " · " + strings.TrimPrefix(p.Folder+"/"+p.Name, "/")
	case p.Folder != "":
		return " · " + p.Folder
	case p.Device != "":
		return " · " + a.deviceName(p.Device)
	}
	return ""
}

// -------------------------------------------------------------- detail

// para adds text wrapped to w columns.
func para(rows []row, text string, st style, w int) []row {
	for _, l := range wrap(text, w) {
		rows = append(rows, line(l, st))
	}
	return rows
}

func (a *App) detailRows(w int) []row {
	if m, ok := a.modal.(*confirm); ok {
		rows := para(nil, m.message, bold, w)
		return append(rows, row{}, line("o : "+m.yes+"    Échap : annuler", dim))
	}
	if !a.online {
		if !a.loaded {
			return nil
		}
		return para(nil, a.down, red, w)
	}
	e, ok := a.current()
	if !ok {
		return nil
	}
	switch e.kind {
	case entFolder:
		if f, ok := a.folder(e.id); ok {
			return a.folderRows(f, w)
		}
	case entDevice:
		if d, ok := a.device(e.id); ok {
			return a.deviceRows(d, w)
		}
	case entOffered:
		if o, ok := a.offered(e.id); ok {
			t := o.Label
			if t == "" {
				t = o.ID
			}
			rows := []row{line(t, bold), line("Proposé par "+a.deviceName(o.Device), dim), {}}
			enter := "choisir où le ranger sur cet ordinateur et le synchroniser"
			if a.ov.status.Untrusted {
				enter = "le garder ici, chiffré"
			}
			rows = para(rows, "Entrée : "+enter+".", 0, w)
			return para(append(rows, row{}), "x : ne plus le proposer ici.", dim, w)
		}
	case entRemoved:
		if title, ok := a.removed(e.id); ok {
			rows := []row{line(title, bold), line("Retiré de ce nœud", dim), {}}
			rows = para(rows, "Entrée : le garder de nouveau. Les copies chiffrées qu'il avait sont restées sur ce disque.", 0, w)
			return para(append(rows, row{}), "Des appareils de confiance le partagent peut-être encore : ce nœud ne le reprend pas de lui-même.", dim, w)
		}
	case entNewFolder:
		rows := []row{line("Nouveau dossier", bold), {}}
		rows = para(rows, "Entrée : choisir le chemin, le nom, le type et les appareils avec qui le partager.", 0, w)
		rows = append(rows, row{})
		return para(rows, "Pour recevoir un dossier qui existe déjà sur un autre appareil, ne le créez pas ici : "+
			"partagez-le depuis cet appareil, il apparaîtra dans « Dossiers proposés ». "+
			"Deux dossiers créés avec le même nom restent deux dossiers distincts.", dim, w)
	case entAddDevice:
		rows := []row{line("Ajouter un appareil", bold), {}}
		rows = para(rows, "Entrée : montrer un code à scanner, ou adopter un appareil sans écran avec la chaîne qu'il affiche. "+
			"Vous choisissez sa confiance et les dossiers à lui partager.", 0, w)
		return rows
	case entProblem:
		if p, ok := a.problem(e.id); ok {
			return a.problemRows(p, w)
		}
	}
	return para(nil, "Il n'existe plus.", dim, w)
}

func promptRows(p *prompt, w int) []row {
	rows := para(nil, p.title, bold, w)
	if p.help != "" {
		rows = para(rows, p.help, dim, w)
	}
	rows = append(rows, row{})
	// The end of the text, so that what is typed shows.
	v := string(p.value)
	for textWidth(v) > w-3 {
		_, v = cutWidth(v, 1)
	}
	return append(rows, line("> ", dim).add(v, 0).add(" ", reverse))
}

// pickerRows also returns the first and the last row of the choice selected.
func pickerRows(p *picker, w int) (rows []row, first, last int) {
	rows = para(nil, p.title, bold, w)
	if p.help != "" {
		rows = para(rows, p.help, dim, w)
	}
	rows = append(rows, row{})
	for i, o := range p.options {
		mark := "  "
		if p.multi {
			mark = "[ ] "
			if p.chosen[o.value] {
				mark = "[x] "
			}
		}
		opt := []row{line(mark+o.label, 0)}
		switch {
		case o.detail == "":
		case textWidth(mark+o.label+"  "+o.detail) <= w:
			opt[0] = opt[0].add("  "+o.detail, dim)
		default:
			// The explanation on its own lines, under the label.
			indent := strings.Repeat(" ", textWidth(mark)+2)
			for _, l := range wrap(o.detail, w-len(indent)) {
				opt = append(opt, line(indent+l, dim))
			}
		}
		if i == p.cursor {
			for k := range opt {
				for j := range opt[k].spans {
					opt[k].spans[j].st |= reverse
				}
				opt[k].fill = reverse
			}
			first, last = len(rows), len(rows)+len(opt)-1
		}
		rows = append(rows, opt...)
	}
	return rows, first, last
}

func (a *App) folderRows(f node.FolderStatus, w int) []row {
	rows := []row{line(folderTitle(f), bold), line(a.folderState(f)+" · "+fmt.Sprintf("%d fichiers · %s", f.LocalFiles, fr.Bytes(f.LocalBytes)), dim)}
	rows = append(rows, line(f.Path, 0), line("Identifiant "+f.ID+" · "+typeLabel(f.Type), dim), row{})
	if f.PendingDeletions > 0 {
		rows = para(rows, fmt.Sprintf("%d suppressions attendent votre confirmation (d).", f.PendingDeletions), red, w)
		rows = append(rows, row{})
	}
	if n := f.ReceiveOnlyChanges; n > 0 {
		rows = append(para(rows, fr.LocalChanges(n)+".", 0, w), row{})
	}
	rows = append(rows, line("Partagé avec", bold))
	if len(f.Devices) == 0 {
		rows = append(rows, line("  aucun appareil : ce dossier ne quitte pas cet ordinateur", dim))
	}
	for _, id := range f.Devices {
		if d, ok := a.device(id); ok {
			mark := line("  ○ ", dim)
			if d.Connected {
				mark = line("  ● ", green)
			}
			rows = append(rows, mark.add(name(d), 0).add("  "+a.deviceMeta(d), dim))
		} else {
			rows = append(rows, line("  ? "+shortID(id), 0).add("  n'est plus dans le groupe", dim))
		}
	}
	if len(f.Conflicts) > 0 {
		rows = append(rows, row{}, line("Conflits (c)", bold))
		for _, c := range f.Conflicts {
			rows = append(rows, line("  "+c, 0))
		}
	}
	if len(f.Errors) > 0 {
		rows = append(rows, row{}, line("Fichiers en erreur", bold))
		for _, e := range f.Errors {
			rows = append(rows, line("  "+e.Name, red).add("  "+e.Message, dim))
		}
	}
	return rows
}

func (a *App) deviceRows(d node.DeviceStatus, w int) []row {
	rows := []row{line(name(d), bold), line(a.deviceMeta(d), dim)}
	if d.Problem != "" {
		rows = para(rows, d.Problem, red, w)
	}
	if d.Connected && d.Address != "" {
		rows = append(rows, line("Connecté par "+d.Address, 0))
	}
	rows = append(rows, row{}, line("Identifiant", bold))
	rows = para(rows, d.ID, 0, w)
	if len(d.Addresses) > 0 {
		rows = append(rows, row{}, line("Adresses connues", bold))
		for _, ad := range d.Addresses {
			rows = append(rows, line("  "+ad, 0))
		}
	}
	rows = append(rows, row{}, line("Dossiers partagés", bold))
	n := 0
	for _, f := range a.ov.folders {
		if slices.Contains(f.Devices, d.ID) {
			rows = append(rows, line("  "+folderTitle(f), 0).add("  "+a.folderState(f), dim))
			n++
		}
	}
	if n == 0 {
		rows = append(rows, line("  aucun", dim))
	}
	rows = append(rows, row{})
	if why := fr.HereOnly(a.ov.status, d.ID); why != "" {
		return para(rows, why, dim, w)
	}
	return para(rows, "Retirer un appareil du groupe (x) le retire chez tous vos appareils ; ses fichiers restent chez lui, "+
		"mais plus rien ne lui est envoyé.", dim, w)
}

func (a *App) problemRows(p node.Problem, w int) []row {
	st := bold
	if p.Level == "error" {
		st |= red
	}
	rows := para(nil, fr.Label(fr.Problem, p.Kind), st, w)
	if wh := strings.TrimPrefix(where(p, a), " · "); wh != "" {
		rows = para(rows, wh, 0, w)
	}
	if p.Source != "" {
		src := p.SourceName
		if src == "" {
			src = shortID(p.Source)
		}
		rows = append(rows, line("Signalé par "+src+", "+a.ago(p.Reported), dim))
	} else if !p.Since.IsZero() {
		rows = append(rows, line("Depuis "+a.ago(p.Since), dim))
	}
	rows = append(rows, row{})
	rows = para(rows, p.Message, 0, w)
	if p.Kind == "no-recovery-sheet" {
		rows = para(append(rows, row{}), fr.NoSheet, 0, w)
	}
	if act := problemAction(p); act != "" {
		rows = append(rows, row{})
		rows = para(rows, "Entrée : "+act+".", dim, w)
	}
	return rows
}

func (a *App) pairRows(pv *pairView, w int) []row {
	rows := []row{line(" Scannez ce code avec le nouvel appareil, ou collez-y le texte dessous.", bold)}
	rows = append(rows, line(" Code coupé ? Agrandissez la fenêtre ou réduisez la police.", dim), row{})
	for _, l := range strings.Split(strings.TrimRight(pv.offer.QR.Terminal(), "\n"), "\n") {
		rows = append(rows, line(" "+l, 0))
	}
	rows = append(rows, row{})
	rows = para(rows, pv.offer.Payload, 0, w-1)
	left := pv.offer.Expires.Sub(a.now()).Round(time.Second)
	if left > 0 {
		rows = append(rows, row{}, line(fmt.Sprintf(" Valable encore %d:%02d, usage unique.", int(left.Minutes()), int(left.Seconds())%60), dim))
	} else {
		rows = append(rows, row{}, line(" Expiré : Échap, puis créez un nouveau code.", red))
	}
	return rows
}

func sheetRows(sv *sheetView, w int) []row {
	s := sv.sheet
	rows := []row{line(" Fiche de secours, créée le "+s.Created.Local().Format("2006-01-02 15:04"), bold)}
	rows = append(rows, line(" Dossiers : "+strings.Join(s.Folders, ", "), 0), line(" Nœuds non fiables : "+strings.Join(s.Nodes, ", "), 0), row{})
	if s.Connected != nil && len(s.Connected) == 0 {
		rows = append(para(rows, fr.SheetUnreceived, red, w-1), row{})
	}
	rows = para(rows, "Imprimez-la, ou recopiez-la jusqu'à la ligne de tirets, et rangez-la hors ligne. Avec elle et un de ces nœuds, un nouvel appareil "+
		"restaure ces dossiers : "+brand.CLIName+" restore FICHIER DOSSIER. "+fr.NoSheet+" Qui la lit peut lire ces dossiers. "+
		"Elle ne couvre pas les clés renouvelées après sa création.", dim, w-1)
	rows = append(rows, row{})
	// Wrapped rather than cut on a narrow screen: what is copied has to be
	// the whole of it.
	for _, l := range wrap(strings.TrimRight(vault.SheetLayout(s.Text), "\n")+"\n"+fr.SheetEnd, w-1) {
		rows = append(rows, line(" "+l, 0))
	}
	if s.QR != nil {
		rows = append(rows, row{}, line(" Le même texte en QR code (coupé ? agrandissez la fenêtre ou réduisez la police) :", dim), row{})
		for _, l := range strings.Split(strings.TrimRight(s.QR.Terminal(), "\n"), "\n") {
			rows = append(rows, line(" "+l, 0))
		}
	}
	return rows
}

// ------------------------------------------------------------- labels

func typeLabel(t string) string {
	switch t {
	case "sendreceive", "":
		return "envoi et réception"
	case "sendonly":
		return "envoi seul"
	case "receiveonly":
		return "réception seule"
	case "vault":
		return "coffre chiffré"
	}
	return t
}

func (a *App) folderState(f node.FolderStatus) string {
	switch {
	case f.Paused:
		return "suspendu"
	case f.State == "error" || f.State == "scanning":
		return fr.Label(fr.State, string(f.State))
	case f.NeedFiles+f.NeedDeletions > 0:
		return fmt.Sprintf("%d à recevoir", f.NeedFiles+f.NeedDeletions)
	}
	return "à jour"
}

func (a *App) deviceMeta(d node.DeviceStatus) string {
	parts := []string{}
	switch {
	case d.Connected:
		parts = append(parts, "connecté")
	case d.SeenVia != nil && d.SeenVia.Name != "":
		// Seen through another device of the group (D64).
		parts = append(parts, "vu via "+d.SeenVia.Name+" "+a.ago(d.SeenVia.At))
	default:
		parts = append(parts, "vu "+a.ago(d.LastSeen))
	}
	if d.Trust == "untrusted" {
		parts = append(parts, "non fiable")
	} else {
		parts = append(parts, "de confiance")
	}
	if d.Hub {
		parts = append(parts, "pivot")
	}
	return strings.Join(parts, " · ")
}

func (a *App) ago(t time.Time) string {
	if t.IsZero() {
		return "jamais"
	}
	d := a.now().Sub(t)
	switch {
	case d < time.Minute:
		return "à l'instant"
	case d < time.Hour:
		return fmt.Sprintf("il y a %d min", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("il y a %d h", int(d.Hours()))
	}
	return fmt.Sprintf("il y a %d j", int(d.Hours()/24))
}
