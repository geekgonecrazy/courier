package mailsync

import "testing"

func TestClassifyFolder(t *testing.T) {
	cases := []struct {
		name    string
		delim   string
		attrs   []string
		want    FolderKind
		comment string
	}{
		{"INBOX", "/", nil, KindInbox, "INBOX is always the inbox"},
		{"inbox", "/", nil, KindInbox, "case-insensitive"},
		{"Work", "/", nil, KindOther, "an ordinary folder"},
		{"Sent Messages", "/", nil, KindSent, "iCloud"},
		{"Deleted Messages", "/", nil, KindTrash, "iCloud"},
		{"Junk", "/", nil, KindJunk, "iCloud and others"},
		{"Drafts", "/", nil, KindDrafts, "iCloud and others"},
		{"Archive", "/", nil, KindArchive, "iCloud and others"},
		{"[Gmail]/Sent Mail", "/", nil, KindSent, "Gmail"},
		{"[Gmail]/All Mail", "/", nil, KindArchive, "Gmail (not synced: see withoutGmailSystemFolders)"},
		{"[Gmail]/Spam", "/", nil, KindJunk, "Gmail"},
		{"[Gmail]/Trash", "/", nil, KindTrash, "Gmail"},
		{"[Gmail]/Drafts", "/", nil, KindDrafts, "Gmail"},
		{"[Gmail]/Important", "/", nil, KindOther, "Gmail views Courier leaves alone"},
		{"[Gmail]/Starred", "/", nil, KindOther, "Gmail views Courier leaves alone"},
		{"[Gmail]/Chats", "/", nil, KindOther, "Gmail views Courier leaves alone"},
		{"INBOX/Work", "/", nil, KindOther, "a subfolder of INBOX is not the inbox"},
		{"Archive/2024", "/", nil, KindArchive, "subfolders inherit the kind"},
		{"Sent.Old", ".", nil, KindSent, "dot delimiter"},
		{"Odd Name", "/", []string{"\\Sent"}, KindSent, "SPECIAL-USE wins"},
		{"INBOX", "/", []string{"\\Trash"}, KindTrash, "SPECIAL-USE beats the name too"},
		{"Stuff", "/", []string{"\\HasNoChildren", "\\Flagged"}, KindOther, "irrelevant attributes"},
	}
	for _, c := range cases {
		if got := classifyFolder(c.name, c.delim, c.attrs); got != c.want {
			t.Errorf("classifyFolder(%q, %q, %v) = %d, want %d (%s)", c.name, c.delim, c.attrs, got, c.want, c.comment)
		}
	}
}

func TestFolderSpecsOrderInboxFirst(t *testing.T) {
	specs := folderSpecs([]FolderInfo{
		{Name: "Archive", Delimiter: "/"},
		{Name: "Sent Messages", Delimiter: "/", Attrs: []string{"\\Sent"}},
		{Name: "INBOX", Delimiter: "/"},
		{Name: "Junk", Delimiter: "/"},
	})
	var names []string
	for _, s := range specs {
		names = append(names, s.Name)
	}
	want := []string{"INBOX", "Archive", "Junk", "Sent Messages"}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("order = %v, want %v", names, want)
		}
	}
	if specs[3].Kind != int32(KindSent) {
		t.Fatalf("sent kind from SPECIAL-USE not recorded: %+v", specs[3])
	}
}
