package mailsync

import (
	"sort"
	"strings"

	"github.com/geekgonecrazy/courier/store"
)

// FolderKind mirrors courierv1.MailFolderKind.
type FolderKind int32

const (
	KindUnspecified FolderKind = 0
	KindInbox       FolderKind = 1
	KindSent        FolderKind = 2
	KindDrafts      FolderKind = 3
	KindJunk        FolderKind = 4
	KindTrash       FolderKind = 5
	KindArchive     FolderKind = 6
	KindOther       FolderKind = 7
)

// wellKnown maps folder-name components to folder kinds. Servers that don't
// advertise SPECIAL-USE (iCloud among them) still use conventional names:
// Apple uses "Sent Messages" and "Deleted Messages", Gmail "Sent Mail",
// "Spam", "Trash" and "All Mail", others plain "Sent", "Drafts", "Junk",
// "Trash", "Archive".
var wellKnown = map[string]FolderKind{
	"inbox": KindInbox,

	"sent":          KindSent,
	"sent mail":     KindSent,
	"sent items":    KindSent,
	"sent messages": KindSent,

	"drafts": KindDrafts,
	"draft":  KindDrafts,

	"junk":        KindJunk,
	"spam":        KindJunk,
	"junk mail":   KindJunk,
	"junk e-mail": KindJunk,
	"junk email":  KindJunk,
	"bulk mail":   KindJunk,

	"trash":            KindTrash,
	"deleted":          KindTrash,
	"deleted items":    KindTrash,
	"deleted messages": KindTrash,
	"bin":              KindTrash,

	"archive":  KindArchive,
	"archives": KindArchive,
	"all mail": KindArchive,
}

// classifyFolder decides a folder's kind. SPECIAL-USE attributes win when
// the server advertises them; otherwise the name is matched against
// well-known names, leaf first, then its ancestors (so "Archive/2024" is an
// archive folder and "INBOX/Work" is not an inbox).
func classifyFolder(name, delimiter string, attrs []string) FolderKind {
	for _, a := range attrs {
		switch strings.ToLower(a) {
		case "\\sent":
			return KindSent
		case "\\drafts":
			return KindDrafts
		case "\\junk":
			return KindJunk
		case "\\trash":
			return KindTrash
		case "\\archive":
			return KindArchive
		}
	}
	if strings.EqualFold(name, "INBOX") {
		return KindInbox
	}
	if delimiter == "" {
		delimiter = "/"
	}
	parts := strings.Split(name, delimiter)
	for i := len(parts) - 1; i >= 0; i-- {
		part := strings.ToLower(strings.TrimSpace(parts[i]))
		// Only the mailbox named exactly INBOX is the inbox; "INBOX/Work"
		// is an ordinary subfolder.
		if i < len(parts)-1 && part == "inbox" {
			continue
		}
		if kind, ok := wellKnown[part]; ok {
			return kind
		}
	}
	return KindOther
}

// folderSpecs converts a LIST result into store specs ordered INBOX first and
// then by name, so the inbox becomes useful first on a first sync.
func folderSpecs(folders []FolderInfo) []store.FolderSpec {
	specs := make([]store.FolderSpec, 0, len(folders))
	for _, f := range folders {
		specs = append(specs, store.FolderSpec{
			Name:      f.Name,
			Delimiter: f.Delimiter,
			Kind:      int32(classifyFolder(f.Name, f.Delimiter, f.Attrs)),
		})
	}
	sort.Slice(specs, func(i, j int) bool {
		if (specs[i].Kind == int32(KindInbox)) != (specs[j].Kind == int32(KindInbox)) {
			return specs[i].Kind == int32(KindInbox)
		}
		return specs[i].Name < specs[j].Name
	})
	return specs
}
