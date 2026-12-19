// Package mailsync syncs mail from IMAP accounts into the store.
//
// The engine speaks to a mail server through the small Conn interface
// (imap.go, implemented with github.com/emersion/go-imap/v2); everything
// else here is transport-independent: MIME parsing (mime.go), folder
// classification (folders.go), the per-account connection pool (pool.go)
// and the sync algorithm itself (engine.go).
//
// The algorithm, per folder: track UIDVALIDITY (when it changes, the same
// UIDs denote new messages, so old rows are kept but marked absent), fetch
// messages with UIDs above the highest one seen, detect messages moved or
// deleted upstream by comparing the server's UID set with the local one
// (kept, marked absent), apply flag changes (with CONDSTORE when the server
// has it, a full flag scan otherwise), and backfill older mail in pages.
// The first sync only takes the newest N messages so a large mailbox becomes
// useful quickly.
package mailsync
