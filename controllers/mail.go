package controllers

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/geekgonecrazy/courier/config"
	"github.com/geekgonecrazy/courier/core/mailsync"
	"github.com/geekgonecrazy/courier/core/scheduler"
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
}

func NewMailController(st store.Store, engine *mailsync.Engine, sched *scheduler.Scheduler, cfg config.MailConfig) *MailController {
	return &MailController{Store: st, Mail: engine, Scheduler: sched, Cfg: cfg, Now: time.Now}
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
	patch, tlsMode, err := validateMailSettings(req.GetLabel(), req.GetImapHost(), req.GetImapPort(), req.GetTlsMode(), req.GetUsername())
	if err != nil {
		return nil, err
	}
	enc, err := c.Mail.Secrets.Encrypt([]byte(req.GetPassword()))
	if err != nil {
		return nil, status.Errorf(codes.Internal, "encrypt password: %v", err)
	}
	id, err := c.Store.MailAccounts().Create(ctx, &store.MailAccount{
		UserID: uid, Label: patch.Label, Host: patch.Host, Port: patch.Port, TLSMode: tlsMode,
		Username: patch.Username, PasswordEnc: enc, Enabled: !req.GetDisabled(), CreatedAt: c.Now(),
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
	patch, tlsMode, err := validateMailSettings(req.GetLabel(), req.GetImapHost(), req.GetImapPort(), req.GetTlsMode(), req.GetUsername())
	if err != nil {
		return nil, err
	}
	p := store.MailAccountPatch{
		Label: patch.Label, Host: patch.Host, Port: patch.Port, TLSMode: tlsMode,
		Username: patch.Username, Enabled: !req.GetDisabled(),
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
func validateMailSettings(label, host string, port int32, tlsMode courierv1.TlsMode, username string) (store.MailAccountPatch, int32, error) {
	p := store.MailAccountPatch{Host: strings.TrimSpace(host), Username: strings.TrimSpace(username), Label: strings.TrimSpace(label)}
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
		FolderID: req.GetFolderId(), UnreadOnly: req.GetUnreadOnly(), Limit: pageSize, Offset: offset,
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
	if strings.TrimSpace(req.GetQuery()) == "" && strings.TrimSpace(req.GetFrom()) == "" && strings.TrimSpace(req.GetTo()) == "" {
		return nil, status.Error(codes.InvalidArgument, "query, from, or to is required")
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
		AccountID: req.GetAccountId(), Limit: limit, Offset: req.GetOffset(),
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

// --- sending ---

// SendMail never sends. Sending is not implemented; the config flag
// mail.sending_enabled (off by default) is where a future implementation
// gets switched on, deliberately.
func (c *MailController) SendMail(ctx context.Context, req *courierv1.SendMailRequest) (*courierv1.SendMailResponse, error) {
	if _, err := userID(ctx); err != nil {
		return nil, err
	}
	if !c.Cfg.SendingEnabled {
		return nil, status.Error(codes.FailedPrecondition, "Sending is not enabled yet")
	}
	return nil, status.Error(codes.Unimplemented, "Sending is enabled in config but not implemented yet")
}
