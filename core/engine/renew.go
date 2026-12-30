package engine

// RenewIndex makes a new index of one that went back to an earlier state
// (index.DB.Lost). It reports whether there was a reason to. The versions of
// what changed since then move with it: a pull or a scan must not have read
// them before.
func (f *Folder) RenewIndex() (bool, error) {
	f.lockNow()
	defer f.mu.Unlock()
	return f.db.Renew(f.me)
}
