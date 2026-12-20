package controllers

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/geekgonecrazy/courier/config"
	"github.com/geekgonecrazy/courier/core/google"
	"github.com/geekgonecrazy/courier/core/mailsend"
	"github.com/geekgonecrazy/courier/core/mailsync"
	"github.com/geekgonecrazy/courier/core/scheduler"
	"github.com/geekgonecrazy/courier/core/unsub"
	courierv1 "github.com/geekgonecrazy/courier/models/courier/v1"
	"github.com/geekgonecrazy/courier/store"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Limits on list and search results.
const (
	defaultPageSize = 50
	maxPageSize     = 200
	// triggerWait is how long "sync now" waits for the pass it started
	// before answering; the pass continues in the background either way.
	triggerWait = 20 * time.Second
)

// MailController implements courierv1.MailServiceServer.
type MailController struct {
	courierv1.UnimplementedMailServiceServer
	Store     store.Store
	Mail      *mailsync.Engine
	Scheduler *scheduler.Scheduler // runs the periodic syncs; nil disables triggering
	Cfg       config.MailConfig
	Now       func() time.Time
	// HTTPClient performs HTTP(S) unsubscribe requests. Nil uses a safe client
	// that refuses non-public destinations (tests inject a loopback client).
	HTTPClient *http.Client
}

func NewMailController(st store.Store, engine *mailsync.Engine, sched *scheduler.Scheduler, cfg config.MailConfig) *MailController {
	return &MailController{
		Store: st, Mail: engine, Scheduler: sched, Cfg: cfg, Now: time.Now,
		HTTPClient: unsub.NewHTTPClient(),
	}
}

// --- accounts ---

func (c *MailController) ListMailAccounts(ctx context.Context, _ *courierv1.ListMailAccountsRequest) (*courierv1.ListMailAccountsResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	accounts, err := c.Store.MailAccounts().List(ctx, uid)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list mail accounts: %v", err)
	}
	out := make([]*courierv1.MailAccount, 0, len(accounts))
	for _, a := range accounts {
		out = append(out, mailAccountToProto(a))
	}
	return &courierv1.ListMailAccountsResponse{Accounts: out}, nil
}

func (c *MailController) GetMailAccount(ctx context.Context, req *courierv1.GetMailAccountRequest) (*courierv1.GetMailAccountResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	a, err := c.Store.MailAccounts().Get(ctx, uid, req.GetId())
	if err != nil {
		return nil, mapStoreErr(err, "mail account")
	}
	return &courierv1.GetMailAccountResponse{Account: mailAccountToProto(a)}, nil
}

func (c *MailController) CreateMailAccount(ctx context.Context, req *courierv1.CreateMailAccountRequest) (*courierv1.CreateMailAccountResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.GetPassword()) == "" {
		return nil, status.Error(codes.InvalidArgument, "password is required")
	}
	patch, tlsMode, err := validateMailSettings(req.GetLabel(), req.GetImapHost(), req.GetImapPort(), req.GetTlsMode(), req.GetUsername(),
		req.GetSmtpHost(), req.GetSmtpPort(), req.GetSmtpTlsMode(), req.GetDisplayName(), req.GetSendAsAddresses())
	if err != nil {
		return nil, err
	}
	enc, err := c.Mail.Secrets.Encrypt([]byte(req.GetPassword()))
	if err != nil {
		return nil, status.Errorf(codes.Internal, "encrypt password: %v", err)
	}
	id, err := c.Store.MailAccounts().Create(ctx, &store.MailAccount{
		UserID: uid, Label: patch.Label, Host: patch.Host, Port: patch.Port, TLSMode: tlsMode,
		Username: patch.Username, SMTPHost: patch.SMTPHost, SMTPPort: patch.SMTPPort, SMTPTLSMode: patch.SMTPTLSMode,
		DisplayName: patch.DisplayName, SendAsAddresses: patch.SendAsAddresses,
		PasswordEnc: enc, Enabled: !req.GetDisabled(), CreatedAt: c.Now(),
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "create mail account: %v", err)
	}
	// The first sync starts right away in the background.
	c.ensureScheduled(id)
	a, err := c.Store.MailAccounts().Get(ctx, uid, id)
	if err != nil {
		return nil, mapStoreErr(err, "mail account")
	}
	return &courierv1.CreateMailAccountResponse{Account: mailAccountToProto(a)}, nil
}

func (c *MailController) UpdateMailAccount(ctx context.Context, req *courierv1.UpdateMailAccountRequest) (*courierv1.UpdateMailAccountResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := c.Store.MailAccounts().Get(ctx, uid, req.GetId()); err != nil {
		return nil, mapStoreErr(err, "mail account")
	}
	patch, tlsMode, err := validateMailSettings(req.GetLabel(), req.GetImapHost(), req.GetImapPort(), req.GetTlsMode(), req.GetUsername(),
		req.GetSmtpHost(), req.GetSmtpPort(), req.GetSmtpTlsMode(), req.GetDisplayName(), req.GetSendAsAddresses())
	if err != nil {
		return nil, err
	}
	p := store.MailAccountPatch{
		Label: patch.Label, Host: patch.Host, Port: patch.Port, TLSMode: tlsMode,
		Username: patch.Username, SMTPHost: patch.SMTPHost, SMTPPort: patch.SMTPPort, SMTPTLSMode: patch.SMTPTLSMode,
		DisplayName: patch.DisplayName, SendAsAddresses: patch.SendAsAddresses,
		Enabled: !req.GetDisabled(),
	}
	if req.GetPassword() != "" {
		if p.PasswordEnc, err = c.Mail.Secrets.Encrypt([]byte(req.GetPassword())); err != nil {
			return nil, status.Errorf(codes.Internal, "encrypt password: %v", err)
		}
	}
	if err := c.Store.MailAccounts().Update(ctx, uid, req.GetId(), p); err != nil {
		return nil, mapStoreErr(err, "mail account")
	}
	// A pooled session was logged in with the old settings.
	c.Mail.Pool.Forget(req.GetId())
	// Settings may have changed what the sync can reach: run a pass soon.
	if p.Enabled {
		c.ensureScheduled(req.GetId())
		c.wake(req.GetId())
	} else if c.Scheduler != nil {
		c.Scheduler.Remove(req.GetId())
	}
	a, err := c.Store.MailAccounts().Get(ctx, uid, req.GetId())
	if err != nil {
		return nil, mapStoreErr(err, "mail account")
	}
	return &courierv1.UpdateMailAccountResponse{Account: mailAccountToProto(a)}, nil
}

func (c *MailController) DeleteMailAccount(ctx context.Context, req *courierv1.DeleteMailAccountRequest) (*courierv1.DeleteMailAccountResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	if c.Scheduler != nil {
		c.Scheduler.Remove(req.GetId())
	}
	c.Mail.Pool.Forget(req.GetId())
	if err := c.Store.MailAccounts().Delete(ctx, uid, req.GetId()); err != nil {
		return nil, mapStoreErr(err, "mail account")
	}
	return &courierv1.DeleteMailAccountResponse{}, nil
}

func (c *MailController) TestMailAccount(ctx context.Context, req *courierv1.TestMailAccountRequest) (*courierv1.TestMailAccountResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	a, err := c.Store.MailAccounts().Get(ctx, uid, req.GetId())
	if err != nil {
		return nil, mapStoreErr(err, "mail account")
	}
	count, caps, err := c.Mail.TestConnection(ctx, a)
	if err != nil {
		// The failure is the answer, not a transport error: the UI shows it.
		return &courierv1.TestMailAccountResponse{Ok: false, Error: err.Error()}, nil
	}
	return &courierv1.TestMailAccountResponse{Ok: true, FolderCount: int32(count), Capabilities: caps}, nil
}

func (c *MailController) TriggerMailSync(ctx context.Context, req *courierv1.TriggerMailSyncRequest) (*courierv1.TriggerMailSyncResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	a, err := c.Store.MailAccounts().Get(ctx, uid, req.GetId())
	if err != nil {
		return nil, mapStoreErr(err, "mail account")
	}
	if !a.Enabled {
		return nil, status.Error(codes.FailedPrecondition, "mail account is disabled")
	}
	if c.Scheduler != nil {
		c.Scheduler.Ensure(req.GetId(), 0)
		// ErrTimeout just means the pass is still going: the account row
		// says so (syncing = true) and the pass finishes in background.
		if err := c.Scheduler.Trigger(ctx, req.GetId(), triggerWait); err != nil && ctx.Err() != nil {
			return nil, status.FromContextError(ctx.Err()).Err()
		}
	} else {
		// Without a scheduler (tests, one-shot tools) run inline.
		if _, err := c.Mail.Sync(ctx, req.GetId()); err != nil {
			return nil, status.Errorf(codes.Internal, "sync: %v", err)
		}
	}
	a, err = c.Store.MailAccounts().Get(ctx, uid, req.GetId())
	if err != nil {
		return nil, mapStoreErr(err, "mail account")
	}
	return &courierv1.TriggerMailSyncResponse{Account: mailAccountToProto(a)}, nil
}

// validateMailSettings normalizes connection settings and applies defaults:
// the label falls back to the username, the port to the usual one for the
// TLS mode, and an unspecified TLS mode means implicit TLS.
// normalizeSendAsAddresses validates the extra addresses an account may send
// from: each must parse as an email address; duplicates (case-insensitive)
// and blanks are dropped. The bare address is kept.
func normalizeSendAsAddresses(list []string) ([]string, error) {
	out := make([]string, 0, len(list))
	seen := map[string]bool{}
	for _, raw := range list {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		a, err := mail.ParseAddress(raw)
		if err != nil || strings.ContainsAny(a.Address, "\r\n") || strings.ContainsAny(a.Name, "\r\n") {
			return nil, status.Errorf(codes.InvalidArgument, "send-as address %q is not a valid email address", raw)
		}
		key := strings.ToLower(a.Address)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, a.Address)
	}
	return out, nil
}

func validateMailSettings(label, host string, port int32, tlsMode courierv1.TlsMode, username string,
	smtpHost string, smtpPort int32, smtpTLS courierv1.TlsMode, displayName string, sendAs []string) (store.MailAccountPatch, int32, error) {
	names, err := normalizeSendAsAddresses(sendAs)
	if err != nil {
		return store.MailAccountPatch{}, 0, err
	}
	displayName = strings.TrimSpace(displayName)
	if strings.ContainsAny(displayName, "\r\n\x00") {
		return store.MailAccountPatch{}, 0, status.Error(codes.InvalidArgument, "display_name must not contain line breaks")
	}
	p := store.MailAccountPatch{
		Host: strings.TrimSpace(host), Username: strings.TrimSpace(username), Label: strings.TrimSpace(label),
		SMTPHost: strings.TrimSpace(smtpHost), SMTPPort: smtpPort, SMTPTLSMode: int32(smtpTLS),
		DisplayName: displayName, SendAsAddresses: names,
	}
	if p.Host == "" {
		return p, 0, status.Error(codes.InvalidArgument, "imap_host is required")
	}
	if p.Username == "" {
		return p, 0, status.Error(codes.InvalidArgument, "username is required")
	}
	if p.Label == "" {
		p.Label = p.Username
	}
	if tlsMode == courierv1.TlsMode_TLS_MODE_UNSPECIFIED {
		tlsMode = courierv1.TlsMode_TLS_MODE_TLS
	}
	if port == 0 {
		if tlsMode == courierv1.TlsMode_TLS_MODE_TLS {
			port = 993
		} else {
			port = 143
		}
	}
	if port < 1 || port > 65535 {
		return p, 0, status.Error(codes.InvalidArgument, "imap_port must be between 1 and 65535")
	}
	if smtpPort < 0 || smtpPort > 65535 {
		return p, 0, status.Error(codes.InvalidArgument, "smtp_port must be between 0 and 65535 (0 picks the default)")
	}
	p.Port = port
	return p, int32(tlsMode), nil
}

// ensureScheduled makes sure the account has a running sync job.
func (c *MailController) ensureScheduled(id int64) {
	if c.Scheduler != nil {
		c.Scheduler.Ensure(id, 0)
	}
}

// wake asks for a run soon without waiting for it.
func (c *MailController) wake(id int64) {
	if c.Scheduler != nil {
		_ = c.Scheduler.Trigger(context.Background(), id, 0)
	}
}

// --- folders and messages ---

func (c *MailController) CreateMailFolder(ctx context.Context, req *courierv1.CreateMailFolderRequest) (*courierv1.CreateMailFolderResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	acct, err := c.Store.MailAccounts().Get(ctx, uid, req.GetAccountId())
	if err != nil {
		return nil, mapStoreErr(err, "mail account")
	}
	if !acct.Enabled {
		return nil, status.Error(codes.FailedPrecondition, "mail account is disabled")
	}
	if err := mailsync.ValidateFolderName(req.GetName(), ""); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%v", err)
	}
	folder, err := c.Mail.CreateFolder(ctx, acct, req.GetName())
	switch {
	case errors.Is(err, mailsync.ErrFolderExists):
		return nil, status.Error(codes.AlreadyExists, "a folder with that name already exists")
	case err != nil:
		return nil, status.Errorf(codes.Unavailable, "could not create the folder on the mail server: %v", err)
	}
	return &courierv1.CreateMailFolderResponse{Folder: mailFolderToProto(folder)}, nil
}

func (c *MailController) ListMailFolders(ctx context.Context, req *courierv1.ListMailFoldersRequest) (*courierv1.ListMailFoldersResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := c.Store.MailAccounts().Get(ctx, uid, req.GetAccountId()); err != nil {
		return nil, mapStoreErr(err, "mail account")
	}
	folders, err := c.Store.MailFolders().List(ctx, uid, req.GetAccountId())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list folders: %v", err)
	}
	out := make([]*courierv1.MailFolder, 0, len(folders))
	for _, f := range folders {
		out = append(out, mailFolderToProto(f))
	}
	return &courierv1.ListMailFoldersResponse{Folders: out}, nil
}

func (c *MailController) ListMailMessages(ctx context.Context, req *courierv1.ListMailMessagesRequest) (*courierv1.ListMailMessagesResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := c.Store.MailFolders().Get(ctx, uid, req.GetFolderId()); err != nil {
		return nil, mapStoreErr(err, "folder")
	}
	offset, err := parsePageToken(req.GetPageToken())
	if err != nil {
		return nil, err
	}
	pageSize := req.GetPageSize()
	if pageSize <= 0 {
		pageSize = defaultPageSize
	}
	if pageSize > maxPageSize {
		pageSize = maxPageSize
	}
	msgs, next, err := c.Store.MailMessages().List(ctx, uid, store.MessageListFilter{
		FolderID: req.GetFolderId(), UnreadOnly: req.GetUnreadOnly(),
		UnsubscribableOnly: req.GetUnsubscribableOnly(), AfterUnsubscribeOnly: req.GetAfterUnsubscribeOnly(),
		Limit: pageSize, Offset: offset,
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list messages: %v", err)
	}
	out := make([]*courierv1.MailMessageSummary, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, messageSummaryToProto(m))
	}
	resp := &courierv1.ListMailMessagesResponse{Messages: out}
	if next != nil {
		resp.NextPageToken = pageToken(*next)
	}
	return resp, nil
}

func (c *MailController) GetMailMessage(ctx context.Context, req *courierv1.GetMailMessageRequest) (*courierv1.GetMailMessageResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	m, err := c.Store.MailMessages().Get(ctx, uid, req.GetId())
	if err != nil {
		return nil, mapStoreErr(err, "message")
	}
	return &courierv1.GetMailMessageResponse{Message: messageToProto(m, req.GetIncludeHtml())}, nil
}

func (c *MailController) MarkMailMessageRead(ctx context.Context, req *courierv1.MarkMailMessageReadRequest) (*courierv1.MarkMailMessageReadResponse, error) {
	message, err := c.setRead(ctx, req.GetId(), true)
	if err != nil {
		return nil, err
	}
	return &courierv1.MarkMailMessageReadResponse{Message: message}, nil
}

func (c *MailController) MarkMailMessageUnread(ctx context.Context, req *courierv1.MarkMailMessageUnreadRequest) (*courierv1.MarkMailMessageUnreadResponse, error) {
	message, err := c.setRead(ctx, req.GetId(), false)
	if err != nil {
		return nil, err
	}
	return &courierv1.MarkMailMessageUnreadResponse{Message: message}, nil
}

// setRead marks one message read or unread, on the mail server first.
func (c *MailController) setRead(ctx context.Context, id int64, read bool) (*courierv1.MailMessageSummary, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	m, err := c.Store.MailMessages().Get(ctx, uid, id)
	if err != nil {
		return nil, mapStoreErr(err, "message")
	}
	acct, err := c.Store.MailAccounts().Get(ctx, uid, m.AccountID)
	if err != nil {
		return nil, mapStoreErr(err, "mail account")
	}
	if !acct.Enabled {
		return nil, status.Error(codes.FailedPrecondition, "mail account is disabled")
	}
	change := c.Mail.MarkRead
	if !read {
		change = c.Mail.MarkUnread
	}
	if err := change(ctx, acct, m); err != nil {
		return nil, status.Errorf(codes.Unavailable, "could not change the read state on the mail server: %v", err)
	}
	updated, err := c.Store.MailMessages().Get(ctx, uid, m.ID)
	if err != nil {
		return nil, mapStoreErr(err, "message")
	}
	return messageSummaryToProto(updated), nil
}

// DeleteMailMessage moves a message to the Trash folder of its account on the
// mail server, where it can be restored from any mail app. It is reachable
// from the API and the web UI only, not from MCP.
func (c *MailController) DeleteMailMessage(ctx context.Context, req *courierv1.DeleteMailMessageRequest) (*courierv1.DeleteMailMessageResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	m, err := c.Store.MailMessages().Get(ctx, uid, req.GetId())
	if err != nil {
		return nil, mapStoreErr(err, "message")
	}
	acct, err := c.Store.MailAccounts().Get(ctx, uid, m.AccountID)
	if err != nil {
		return nil, mapStoreErr(err, "mail account")
	}
	if !acct.Enabled {
		return nil, status.Error(codes.FailedPrecondition, "mail account is disabled")
	}
	folders, err := c.Store.MailFolders().List(ctx, uid, m.AccountID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list folders: %v", err)
	}
	var trash *store.MailFolder
	for _, folder := range folders {
		if folder.Kind == int32(mailsync.KindTrash) {
			trash = folder
			break
		}
	}
	if trash == nil {
		return nil, status.Error(codes.FailedPrecondition, "this mail account has no Trash folder, so messages cannot be deleted from here")
	}
	if trash.ID == m.FolderID {
		return nil, status.Error(codes.FailedPrecondition, "message is already in Trash")
	}
	err = c.Mail.MoveMessage(ctx, acct, m, trash)
	switch {
	case errors.Is(err, mailsync.ErrMessageGone):
		return nil, status.Error(codes.FailedPrecondition, "message is no longer in its folder on the mail server; sync and retry")
	case err != nil:
		return nil, status.Errorf(codes.Unavailable, "could not delete the message on the mail server: %v", err)
	}
	return &courierv1.DeleteMailMessageResponse{}, nil
}

func (c *MailController) MoveMailMessage(ctx context.Context, req *courierv1.MoveMailMessageRequest) (*courierv1.MoveMailMessageResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	m, err := c.Store.MailMessages().Get(ctx, uid, req.GetId())
	if err != nil {
		return nil, mapStoreErr(err, "message")
	}
	acct, err := c.Store.MailAccounts().Get(ctx, uid, m.AccountID)
	if err != nil {
		return nil, mapStoreErr(err, "mail account")
	}
	if !acct.Enabled {
		return nil, status.Error(codes.FailedPrecondition, "mail account is disabled")
	}
	dest, err := c.Store.MailFolders().Get(ctx, uid, req.GetDestinationFolderId())
	if err != nil {
		return nil, mapStoreErr(err, "folder")
	}
	if dest.AccountID != m.AccountID {
		return nil, status.Error(codes.InvalidArgument, "destination folder must belong to the same mail account")
	}
	err = c.Mail.MoveMessage(ctx, acct, m, dest)
	switch {
	case errors.Is(err, mailsync.ErrSameFolder):
		return nil, status.Error(codes.InvalidArgument, "message is already in that folder")
	case errors.Is(err, mailsync.ErrMessageGone):
		return nil, status.Error(codes.FailedPrecondition, "message is no longer in its folder on the mail server; sync and retry")
	case err != nil:
		return nil, status.Errorf(codes.Unavailable, "could not move the message on the mail server: %v", err)
	}
	updated, err := c.Store.MailMessages().Get(ctx, uid, m.ID)
	if err != nil {
		return nil, mapStoreErr(err, "message")
	}
	return &courierv1.MoveMailMessageResponse{Message: messageSummaryToProto(updated)}, nil
}

// maxMoveBatch is how many message IDs one MoveMailMessages call takes.
const maxMoveBatch = 100

// moveFailureReason is why one message of a batch move was not moved, in
// words fit for the response.
func moveFailureReason(err error) string {
	switch {
	case errors.Is(err, mailsync.ErrSameFolder):
		return "message is already in that folder"
	case errors.Is(err, mailsync.ErrMessageGone):
		return "message is no longer in its folder on the mail server; sync and retry"
	default:
		return "could not move the message on the mail server: " + err.Error()
	}
}

// MoveMailMessages moves several messages to one folder of their account in
// a single pass. Messages that cannot move (not found, another account,
// gone from the server, already in the destination, failure on the server)
// are reported in failures; the others are still moved.
func (c *MailController) MoveMailMessages(ctx context.Context, req *courierv1.MoveMailMessagesRequest) (*courierv1.MoveMailMessagesResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	// Unique IDs in the order given.
	ids := make([]int64, 0, len(req.GetIds()))
	seen := make(map[int64]bool, len(req.GetIds()))
	for _, id := range req.GetIds() {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, status.Error(codes.InvalidArgument, "ids is required")
	}
	if len(ids) > maxMoveBatch {
		return nil, status.Errorf(codes.InvalidArgument, "at most %d messages can be moved in one call", maxMoveBatch)
	}
	dest, err := c.Store.MailFolders().Get(ctx, uid, req.GetDestinationFolderId())
	if err != nil {
		return nil, mapStoreErr(err, "folder")
	}
	acct, err := c.Store.MailAccounts().Get(ctx, uid, dest.AccountID)
	if err != nil {
		return nil, mapStoreErr(err, "mail account")
	}
	if !acct.Enabled {
		return nil, status.Error(codes.FailedPrecondition, "mail account is disabled")
	}

	resp := &courierv1.MoveMailMessagesResponse{}
	var candidates []*store.MailMessage
	for _, id := range ids {
		m, err := c.Store.MailMessages().Get(ctx, uid, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				resp.Failures = append(resp.Failures, &courierv1.MoveMailMessageFailure{Id: id, Error: "message not found"})
				continue
			}
			return nil, mapStoreErr(err, "message")
		}
		if m.AccountID != acct.ID {
			resp.Failures = append(resp.Failures, &courierv1.MoveMailMessageFailure{
				Id: id, Error: "destination folder belongs to another mail account",
			})
			continue
		}
		candidates = append(candidates, m)
	}

	for _, o := range c.Mail.MoveMessages(ctx, acct, candidates, dest) {
		if o.Err != nil {
			resp.Failures = append(resp.Failures, &courierv1.MoveMailMessageFailure{Id: o.MessageID, Error: moveFailureReason(o.Err)})
			continue
		}
		updated, err := c.Store.MailMessages().Get(ctx, uid, o.MessageID)
		if err != nil {
			resp.Failures = append(resp.Failures, &courierv1.MoveMailMessageFailure{
				Id: o.MessageID, Error: "moved on the mail server, but the stored message could not be read back",
			})
			continue
		}
		resp.Messages = append(resp.Messages, messageSummaryToProto(updated))
	}
	return resp, nil
}

func (c *MailController) SearchMailMessages(ctx context.Context, req *courierv1.SearchMailMessagesRequest) (*courierv1.SearchMailMessagesResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.GetQuery()) == "" && strings.TrimSpace(req.GetFrom()) == "" && strings.TrimSpace(req.GetTo()) == "" &&
		!req.GetUnsubscribableOnly() && !req.GetAfterUnsubscribeOnly() {
		return nil, status.Error(codes.InvalidArgument, "query, from, to, or a filter is required")
	}
	// Every folder named must be the user's own; an unknown or someone
	// else's folder is refused rather than silently matching nothing.
	for _, id := range req.GetFolderIds() {
		if _, err := c.Store.MailFolders().Get(ctx, uid, id); err != nil {
			return nil, mapStoreErr(err, "folder")
		}
	}
	for _, id := range req.GetExcludeFolderIds() {
		if _, err := c.Store.MailFolders().Get(ctx, uid, id); err != nil {
			return nil, mapStoreErr(err, "folder")
		}
	}
	limit := req.GetLimit()
	if limit <= 0 {
		limit = defaultPageSize
	}
	if limit > maxPageSize {
		limit = maxPageSize
	}
	msgs, next, err := c.Store.MailMessages().Search(ctx, uid, store.MessageSearchFilter{
		Query: req.GetQuery(), From: req.GetFrom(), To: req.GetTo(),
		FolderIDs: req.GetFolderIds(), ExcludeFolderIDs: req.GetExcludeFolderIds(),
		AccountID: req.GetAccountId(), UnsubscribableOnly: req.GetUnsubscribableOnly(),
		AfterUnsubscribeOnly: req.GetAfterUnsubscribeOnly(), Limit: limit, Offset: req.GetOffset(),
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "search: %v", err)
	}
	out := make([]*courierv1.MailMessageSummary, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, messageSummaryToProto(m))
	}
	resp := &courierv1.SearchMailMessagesResponse{Messages: out}
	if next != nil {
		resp.NextOffset = *next
	}
	return resp, nil
}

// --- unsubscribing ---

// statusMessage returns the human-readable message of an error, unwrapping a
// gRPC status error when present.
func statusMessage(err error) string {
	if err == nil {
		return ""
	}
	if st, ok := status.FromError(err); ok {
		return st.Message()
	}
	return err.Error()
}

// UnsubscribeMailMessage carries out the unsubscribe offered by a message's
// List-Unsubscribe header and records the request as a tracked unsubscribe.
// It is available from the web UI only, never over MCP: it makes an external
// request and, for mailto, sends an email.
func (c *MailController) UnsubscribeMailMessage(ctx context.Context, req *courierv1.UnsubscribeMailMessageRequest) (*courierv1.UnsubscribeMailMessageResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	m, err := c.Store.MailMessages().Get(ctx, uid, req.GetId())
	if err != nil {
		return nil, mapStoreErr(err, "message")
	}
	plan, ok := unsub.Choose(m.Unsubscribe)
	if !ok {
		return nil, status.Error(codes.FailedPrecondition, "this message has no usable unsubscribe option")
	}
	acct, err := c.Store.MailAccounts().Get(ctx, uid, m.AccountID)
	if err != nil {
		return nil, mapStoreErr(err, "mail account")
	}
	senderEmail, senderName := "", ""
	if m.From != nil {
		senderEmail = m.From.Email
		senderName = m.From.Name
	}
	requestedAt := c.Now().UTC()
	record := &store.MailUnsubscribeRecord{
		UserID: uid, SourceAccountID: m.AccountID, SourceMessageID: m.ID,
		ListID: m.Unsubscribe.ListID, SenderEmail: senderEmail, SenderName: senderName,
		Subject: m.Subject, Method: plan.Method, Target: plan.Target,
		Status: "pending", RequestedAt: requestedAt,
	}
	if _, err := c.Store.MailUnsubscribes().Create(ctx, record); err != nil {
		return nil, status.Errorf(codes.Internal, "record unsubscribe: %v", err)
	}

	actionErr := c.performUnsubscribe(ctx, acct, plan)
	// Record the outcome even if the caller hung up mid-request.
	finishCtx := context.WithoutCancel(ctx)
	if actionErr != nil {
		errMsg := statusMessage(actionErr)
		if len(errMsg) > 1000 {
			errMsg = errMsg[:1000]
		}
		_, _ = c.Store.MailUnsubscribes().Complete(finishCtx, uid, record.ID, "failed", errMsg, c.Now().UTC())
		return nil, status.Errorf(codes.Unavailable, "unsubscribe failed: %s", errMsg)
	}
	stored, err := c.Store.MailUnsubscribes().Complete(finishCtx, uid, record.ID, "succeeded", "", c.Now().UTC())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "record unsubscribe outcome: %v", err)
	}
	// Mail that arrived after the request may already be stored (for example
	// from a sync overlapping the request); flag it now. Future mail is
	// matched as it syncs.
	if _, err := c.Store.MailUnsubscribes().MarkMessagesAfterUnsubscribe(finishCtx, uid, record.ListID, senderEmail, requestedAt, m.ID); err != nil && c.Mail != nil && c.Mail.Logger != nil {
		c.Mail.Logger.Warn("could not flag messages after unsubscribe", "unsubscribe_id", record.ID, "err", err)
	}
	resp := &courierv1.UnsubscribeMailMessageResponse{Unsubscribe: mailUnsubscribeToProto(stored)}
	if updated, err := c.Store.MailMessages().Get(finishCtx, uid, m.ID); err == nil {
		resp.Message = messageSummaryToProto(updated)
	}
	return resp, nil
}

// ListMailUnsubscribes returns the user's tracked unsubscribe requests, newest
// first. Read-only, so it is also available over MCP.
func (c *MailController) ListMailUnsubscribes(ctx context.Context, _ *courierv1.ListMailUnsubscribesRequest) (*courierv1.ListMailUnsubscribesResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	records, err := c.Store.MailUnsubscribes().List(ctx, uid)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list unsubscribes: %v", err)
	}
	out := make([]*courierv1.MailUnsubscribeRecord, 0, len(records))
	for _, r := range records {
		out = append(out, mailUnsubscribeToProto(r))
	}
	return &courierv1.ListMailUnsubscribesResponse{Unsubscribes: out}, nil
}

// performUnsubscribe executes the chosen unsubscribe plan: an HTTP(S) request
// for one-click/HTTP plans, or an email from the source account for mailto.
func (c *MailController) performUnsubscribe(ctx context.Context, acct *store.MailAccount, plan unsub.Plan) error {
	switch plan.Method {
	case unsub.MethodOneClick, unsub.MethodHTTP:
		client := c.HTTPClient
		if client == nil {
			client = unsub.NewHTTPClient()
		}
		return unsub.PerformHTTP(ctx, client, plan)
	case unsub.MethodMailto:
		return c.sendUnsubscribeMailto(ctx, acct, plan.Target)
	default:
		return errors.New("unsupported unsubscribe method")
	}
}

// sendUnsubscribeMailto sends an unsubscribe email to a mailto: address from
// the message's account. Sending must be enabled (the same gate as Compose).
func (c *MailController) sendUnsubscribeMailto(ctx context.Context, acct *store.MailAccount, target string) error {
	if c.Mail == nil {
		return errors.New("the mail engine is not configured")
	}
	if !c.Cfg.SendingEnabled {
		return errors.New("sending is not enabled on this server, so mailto unsubscribe cannot be used")
	}
	if acct == nil || !acct.Enabled {
		return errors.New("the mail account is disabled")
	}
	mt, err := unsub.ParseMailto(target)
	if err != nil {
		return err
	}
	cfg, primary, err := c.outgoingConfig(acct)
	if err != nil {
		return errors.New(statusMessage(err))
	}
	parsed, err := mail.ParseAddress(primary)
	if err != nil || strings.ContainsAny(parsed.Address, "\r\n") || strings.ContainsAny(parsed.Name, "\r\n") {
		return errors.New("the mail account's username is not an email address, so it cannot send mail")
	}
	from := mail.Address{Name: strings.TrimSpace(acct.DisplayName), Address: parsed.Address}
	to := make([]mail.Address, 0, len(mt.To))
	for _, addr := range mt.To {
		to = append(to, mail.Address{Address: addr})
	}
	sent, err := mailsend.Send(ctx, cfg, mailsend.Message{
		From: from, To: to, Subject: mt.Subject, Text: mt.Body,
	})
	if err != nil {
		if errors.Is(err, google.ErrRevoked) {
			return errors.New("Google access was revoked; sign in again")
		}
		return err
	}
	if !acct.AuthType.IsGoogle() {
		if err := c.Mail.AppendToSent(ctx, acct, sent.Raw); err != nil && c.Mail.Logger != nil {
			c.Mail.Logger.Warn("could not save unsubscribe email in the Sent folder", "account_id", acct.ID, "err", err)
		}
	}
	return nil
}

// --- sending ---

// maxSendAttachmentBytes bounds the total attachment size of one outgoing
// message. The request already carries the attachments in memory, so this is
// a sanity limit, not a transport limit.
const maxSendAttachmentBytes = 25 << 20

// parseSendAddresses parses the recipient strings of a SendMailRequest.
// Blank entries are ignored.
func parseSendAddresses(field string, list []string) ([]mail.Address, error) {
	out := make([]mail.Address, 0, len(list))
	for _, raw := range list {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		a, err := mail.ParseAddress(raw)
		if err != nil || strings.ContainsAny(a.Address, "\r\n") || strings.ContainsAny(a.Name, "\r\n") {
			return nil, status.Errorf(codes.InvalidArgument, "%s: %q is not a valid email address", field, raw)
		}
		out = append(out, *a)
	}
	return out, nil
}

// outgoingConfig builds the SMTP connection configuration and primary sender
// address for an account, decrypting its password or wiring its Google token
// source. The plaintext exists only in the returned config.
func (c *MailController) outgoingConfig(acct *store.MailAccount) (mailsend.Config, string, error) {
	primary := strings.TrimSpace(acct.Email)
	if primary == "" {
		primary = strings.TrimSpace(acct.Username)
	}
	settings := mailsend.ResolveSettings(acct.Host, acct.SMTPHost, acct.SMTPPort, acct.SMTPTLSMode)
	cfg := mailsend.Config{
		Host: settings.Host, Port: settings.Port, TLS: settings.TLS,
		Username: acct.Username, ConnectTimeout: c.Cfg.ConnectTimeout,
	}
	if acct.AuthType.IsGoogle() {
		if c.Mail.Tokens == nil {
			return mailsend.Config{}, "", status.Error(codes.FailedPrecondition, "cannot send from this Google account: this server has no Google token source")
		}
		tokens := c.Mail.Tokens
		cfg.Username = primary
		cfg.OAuth2 = func(ctx context.Context) (string, error) { return tokens.AccessToken(ctx, acct.PasswordEnc) }
		return cfg, primary, nil
	}
	password, err := c.Mail.Secrets.Decrypt(acct.PasswordEnc)
	if err != nil {
		return mailsend.Config{}, "", status.Errorf(codes.Internal, "decrypt password for account %d: %v", acct.ID, err)
	}
	cfg.Password = string(password)
	return cfg, primary, nil
}

// SendMail sends an email through the SMTP server of the chosen mail
// account. It is reachable from the web UI only (the RPC is excluded from
// the MCP tool surface) and is gated by mail.sending_enabled in config.
func (c *MailController) SendMail(ctx context.Context, req *courierv1.SendMailRequest) (*courierv1.SendMailResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	if !c.Cfg.SendingEnabled {
		return nil, status.Error(codes.FailedPrecondition, "Sending is not enabled on this server")
	}
	if req.GetAccountId() == 0 {
		return nil, status.Error(codes.InvalidArgument, "account_id is required")
	}
	acct, err := c.Store.MailAccounts().Get(ctx, uid, req.GetAccountId())
	if err != nil {
		return nil, mapStoreErr(err, "mail account")
	}
	if !acct.Enabled {
		return nil, status.Error(codes.FailedPrecondition, "mail account is disabled")
	}
	to, err := parseSendAddresses("to", req.GetTo())
	if err != nil {
		return nil, err
	}
	cc, err := parseSendAddresses("cc", req.GetCc())
	if err != nil {
		return nil, err
	}
	bcc, err := parseSendAddresses("bcc", req.GetBcc())
	if err != nil {
		return nil, err
	}
	if len(to)+len(cc)+len(bcc) == 0 {
		return nil, status.Error(codes.InvalidArgument, "at least one recipient (to, cc or bcc) is required")
	}
	if strings.ContainsAny(req.GetSubject(), "\r\n") {
		return nil, status.Error(codes.InvalidArgument, "subject must not contain line breaks")
	}
	primary := strings.TrimSpace(acct.Email)
	if primary == "" {
		primary = strings.TrimSpace(acct.Username)
	}
	from := strings.TrimSpace(req.GetFromAddress())
	explicitFrom := from != ""
	if !explicitFrom {
		from = primary
	}
	fromAddr, err := mail.ParseAddress(from)
	if err != nil || strings.ContainsAny(fromAddr.Address, "\r\n") || strings.ContainsAny(fromAddr.Name, "\r\n") {
		if !explicitFrom {
			return nil, status.Error(codes.FailedPrecondition, "the mail account's username is not an email address, so it cannot send mail")
		}
		return nil, status.Errorf(codes.InvalidArgument, "from_address %q is not a valid email address", req.GetFromAddress())
	}
	// The chosen address must be the account's own or one of its configured
	// send-as addresses.
	allowed := strings.EqualFold(fromAddr.Address, primary)
	for _, a := range acct.SendAsAddresses {
		if strings.EqualFold(fromAddr.Address, a) {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, status.Errorf(codes.InvalidArgument, "%q is not a send-as address of this account", fromAddr.Address)
	}
	// The From display name comes from the account's sending identity.
	fromAddr = &mail.Address{Name: strings.TrimSpace(acct.DisplayName), Address: fromAddr.Address}
	var total int
	atts := make([]mailsend.Attachment, 0, len(req.GetAttachments()))
	for _, a := range req.GetAttachments() {
		total += len(a.GetContent())
		if total > maxSendAttachmentBytes {
			return nil, status.Errorf(codes.InvalidArgument, "attachments are too large (at most %d MB in total)", maxSendAttachmentBytes>>20)
		}
		if strings.ContainsAny(a.GetFilename(), "\r\n") || strings.ContainsAny(a.GetContentType(), "\r\n") {
			return nil, status.Error(codes.InvalidArgument, "attachment filename or content type contains a line break")
		}
		atts = append(atts, mailsend.Attachment{
			Filename: a.GetFilename(), ContentType: a.GetContentType(), Content: a.GetContent(),
		})
	}

	cfg, _, err := c.outgoingConfig(acct)
	if err != nil {
		return nil, err
	}

	sent, err := mailsend.Send(ctx, cfg, mailsend.Message{
		From: *fromAddr, To: to, Cc: cc, Bcc: bcc,
		Subject: req.GetSubject(), Text: req.GetBody(), Attachments: atts,
	})
	if err != nil {
		if errors.Is(err, google.ErrRevoked) {
			return nil, status.Error(codes.FailedPrecondition, "Google access was revoked; sign in again")
		}
		return nil, status.Errorf(codes.Unavailable, "could not send the message: %v", err)
	}
	// File a copy in the account's Sent folder for providers that do not
	// save sent mail themselves. Gmail's SMTP server keeps the copy in
	// Gmail's Sent Mail, so appending there too would duplicate it. The mail
	// is already sent either way: failing to save the copy is only logged.
	if !acct.AuthType.IsGoogle() {
		if err := c.Mail.AppendToSent(ctx, acct, sent.Raw); err != nil && c.Mail.Logger != nil {
			c.Mail.Logger.Warn("could not save sent message in the Sent folder", "account_id", acct.ID, "err", err)
		}
	}
	return &courierv1.SendMailResponse{}, nil
}
