// Package calsync syncs calendars from CalDAV accounts into the store.
//
// client.go wraps github.com/emersion/go-webdav's CalDAV client behind a
// small interface; ical.go turns VEVENTs into store rows; engine.go runs the
// sync: discover the account's calendars, then for each one ask the server
// for changes since the last sync token (RFC 6578 sync-collection) and fall
// back to a full report when the server doesn't support it or the token is
// no longer valid.
package calsync
