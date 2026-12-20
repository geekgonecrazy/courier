package controllers

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/geekgonecrazy/courier/core/auth"
	"github.com/geekgonecrazy/courier/core/mailsend"
	courierv1 "github.com/geekgonecrazy/courier/models/courier/v1"
	"github.com/geekgonecrazy/courier/store"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Helpers to convert between store domain types and proto messages.

func tsFrom(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}

func tsFromPtr(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}

func userID(ctx context.Context) (int64, error) {
	uid, err := auth.UserIDFromContext(ctx)
	if err != nil {
		return 0, status.Error(codes.Unauthenticated, "not signed in")
	}
	return uid, nil
}

func mapStoreErr(err error, kind string) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return status.Errorf(codes.NotFound, "%s not found", kind)
	case errors.Is(err, store.ErrConflict):
		return status.Errorf(codes.AlreadyExists, "%s conflict", kind)
	case errors.Is(err, store.ErrForbidden):
		return status.Errorf(codes.PermissionDenied, "%s forbidden", kind)
	default:
		return status.Errorf(codes.Internal, "%s: %v", kind, err)
	}
}

func userToProto(u *store.User) *courierv1.User {
	return &courierv1.User{
		Id:        u.ID,
		Email:     u.Email,
		Name:      u.Name,
		CreatedAt: tsFrom(u.CreatedAt),
	}
}

// --- mail ---

func tlsModeToProto(m int32) courierv1.TlsMode {
	if m == 0 {
		return courierv1.TlsMode_TLS_MODE_TLS
	}
	return courierv1.TlsMode(m)
}

func mailAccountToProto(a *store.MailAccount) *courierv1.MailAccount {
	// The effective SMTP settings: stored values with defaults derived from
	// the IMAP host filled in, so the form shows what sending will use.
	smtp := mailsend.ResolveSettings(a.Host, a.SMTPHost, a.SMTPPort, a.SMTPTLSMode)
	return &courierv1.MailAccount{
		Id:              a.ID,
		Label:           a.Label,
		ImapHost:        a.Host,
		ImapPort:        a.Port,
		TlsMode:         tlsModeToProto(a.TLSMode),
		Username:        a.Username,
		Enabled:         a.Enabled,
		SmtpHost:        smtp.Host,
		SmtpPort:        smtp.Port,
		SmtpTlsMode:     tlsModeToProto(smtp.TLS),
		DisplayName:     a.DisplayName,
		SendAsAddresses: append([]string(nil), a.SendAsAddresses...),
		LastSyncAt:      tsFromPtr(a.LastSyncAt),
		LastError:       a.LastError,
		Syncing:         a.Syncing,
		InitialSyncDone: a.InitialSyncDone,
		FolderCount:     a.FolderCount,
		MessageCount:    a.MessageCount,
		CreatedAt:       tsFrom(a.CreatedAt),
	}
}

func mailFolderToProto(f *store.MailFolder) *courierv1.MailFolder {
	return &courierv1.MailFolder{
		Id:          f.ID,
		AccountId:   f.AccountID,
		Name:        f.Name,
		Delimiter:   f.Delimiter,
		Kind:        courierv1.MailFolderKind(f.Kind),
		TotalCount:  f.TotalCount,
		UnreadCount: f.UnreadCount,
		LastSyncAt:  tsFromPtr(f.LastSyncAt),
	}
}

func addressToProto(a *store.MailAddress) *courierv1.MailAddress {
	if a == nil {
		return nil
	}
	return &courierv1.MailAddress{Name: a.Name, Email: a.Email}
}

func addressesToProto(addrs []store.MailAddress) []*courierv1.MailAddress {
	out := make([]*courierv1.MailAddress, 0, len(addrs))
	for i := range addrs {
		out = append(out, addressToProto(&addrs[i]))
	}
	return out
}

func attachmentsToProto(atts []store.MailAttachment) []*courierv1.MailAttachment {
	out := make([]*courierv1.MailAttachment, 0, len(atts))
	for _, a := range atts {
		out = append(out, &courierv1.MailAttachment{
			Filename:    a.Filename,
			ContentType: a.ContentType,
			Size:        a.Size,
			ContentId:   a.ContentID,
		})
	}
	return out
}

func unsubscribeInfoToProto(i store.MailUnsubscribeInfo) *courierv1.MailUnsubscribeInfo {
	if len(i.URIs) == 0 && i.ListID == "" {
		return nil
	}
	return &courierv1.MailUnsubscribeInfo{
		Uris:     append([]string(nil), i.URIs...),
		OneClick: i.OneClick,
		ListId:   i.ListID,
	}
}

func unsubscribeMethodToProto(m string) courierv1.MailUnsubscribeMethod {
	switch m {
	case "one_click":
		return courierv1.MailUnsubscribeMethod_MAIL_UNSUBSCRIBE_METHOD_ONE_CLICK
	case "http":
		return courierv1.MailUnsubscribeMethod_MAIL_UNSUBSCRIBE_METHOD_HTTP
	case "mailto":
		return courierv1.MailUnsubscribeMethod_MAIL_UNSUBSCRIBE_METHOD_MAILTO
	default:
		return courierv1.MailUnsubscribeMethod_MAIL_UNSUBSCRIBE_METHOD_UNSPECIFIED
	}
}

func unsubscribeStatusToProto(s string) courierv1.MailUnsubscribeStatus {
	switch s {
	case "pending":
		return courierv1.MailUnsubscribeStatus_MAIL_UNSUBSCRIBE_STATUS_PENDING
	case "succeeded":
		return courierv1.MailUnsubscribeStatus_MAIL_UNSUBSCRIBE_STATUS_SUCCEEDED
	case "failed":
		return courierv1.MailUnsubscribeStatus_MAIL_UNSUBSCRIBE_STATUS_FAILED
	default:
		return courierv1.MailUnsubscribeStatus_MAIL_UNSUBSCRIBE_STATUS_UNSPECIFIED
	}
}

func mailUnsubscribeToProto(r *store.MailUnsubscribeRecord) *courierv1.MailUnsubscribeRecord {
	if r == nil {
		return nil
	}
	return &courierv1.MailUnsubscribeRecord{
		Id:              r.ID,
		SourceMessageId: r.SourceMessageID,
		SourceAccountId: r.SourceAccountID,
		ListId:          r.ListID,
		SenderEmail:     r.SenderEmail,
		SenderName:      r.SenderName,
		Subject:         r.Subject,
		Method:          unsubscribeMethodToProto(r.Method),
		Target:          r.Target,
		Status:          unsubscribeStatusToProto(r.Status),
		Error:           r.Error,
		RequestedAt:     tsFrom(r.RequestedAt),
		CompletedAt:     tsFromPtr(r.CompletedAt),
	}
}

// summaryFields fills the header and flag fields shared by the summary and
// the full message.
func summaryFields(m *store.MailMessage) (*courierv1.MailMessageSummary, bool) {
	hasAttachments := len(m.Attachments) > 0
	s := &courierv1.MailMessageSummary{
		Id:               m.ID,
		AccountId:        m.AccountID,
		FolderId:         m.FolderID,
		MessageId:        m.MessageID,
		Subject:          m.Subject,
		From:             addressToProto(m.From),
		To:               addressesToProto(m.To),
		SentAt:           tsFromPtr(m.SentAt),
		InternalAt:       tsFrom(m.InternalAt),
		Size:             m.Size,
		Seen:             m.Seen,
		Flagged:          m.Flagged,
		Draft:            m.Draft,
		Answered:         m.Answered,
		HasAttachments:   hasAttachments,
		Preview:          m.Preview,
		Unsubscribe:      unsubscribeInfoToProto(m.Unsubscribe),
		HasUnsubscribe:   m.Unsubscribe.HasUnsubscribe(),
		AfterUnsubscribe: m.AfterUnsubscribe,
		Unsubscribed:     m.UnsubscribedAt != nil,
		UnsubscribedAt:   tsFromPtr(m.UnsubscribedAt),
	}
	return s, hasAttachments
}

func messageSummaryToProto(m *store.MailMessage) *courierv1.MailMessageSummary {
	s, _ := summaryFields(m)
	return s
}

// messageToProto builds the full message. The HTML body is only included
// when asked for: it is large and hostile, and the plain-text body is the
// safe default.
func messageToProto(m *store.MailMessage, includeHTML bool) *courierv1.MailMessage {
	s, hasAttachments := summaryFields(m)
	out := &courierv1.MailMessage{
		Id:               s.Id,
		AccountId:        s.AccountId,
		FolderId:         s.FolderId,
		MessageId:        s.MessageId,
		Subject:          s.Subject,
		From:             s.From,
		To:               s.To,
		Cc:               addressesToProto(m.Cc),
		SentAt:           s.SentAt,
		InternalAt:       s.InternalAt,
		Size:             s.Size,
		Seen:             s.Seen,
		Flagged:          s.Flagged,
		Draft:            s.Draft,
		Answered:         s.Answered,
		HasAttachments:   hasAttachments,
		Attachments:      attachmentsToProto(m.Attachments),
		Preview:          s.Preview,
		BodyText:         m.BodyText,
		Unsubscribe:      s.Unsubscribe,
		HasUnsubscribe:   s.HasUnsubscribe,
		AfterUnsubscribe: s.AfterUnsubscribe,
		Unsubscribed:     s.Unsubscribed,
		UnsubscribedAt:   s.UnsubscribedAt,
	}
	if includeHTML {
		out.BodyHtml = m.BodyHTML
	}
	return out
}

// --- calendar ---

func calendarAccountToProto(a *store.CalendarAccount) *courierv1.CalendarAccount {
	return &courierv1.CalendarAccount{
		Id:            a.ID,
		Label:         a.Label,
		Url:           a.URL,
		Username:      a.Username,
		Enabled:       a.Enabled,
		LastSyncAt:    tsFromPtr(a.LastSyncAt),
		LastError:     a.LastError,
		Syncing:       a.Syncing,
		CalendarCount: a.CalendarCount,
		EventCount:    a.EventCount,
		CreatedAt:     tsFrom(a.CreatedAt),
	}
}

func calendarToProto(c *store.Calendar) *courierv1.Calendar {
	return &courierv1.Calendar{
		Id:          c.ID,
		AccountId:   c.AccountID,
		Path:        c.Path,
		Name:        c.Name,
		Description: c.Desc,
		Color:       c.Color,
		LastSyncAt:  tsFromPtr(c.LastSyncAt),
	}
}

// calendarEventToProto converts one calendar entry. occurrence is true when
// the entry is a single instance of a repeating event rather than the stored
// event itself.
func calendarEventToProto(e *store.CalendarEvent, occurrence bool) *courierv1.CalendarEvent {
	return &courierv1.CalendarEvent{
		Occurrence:     occurrence,
		Id:             e.ID,
		CalendarId:     e.CalendarID,
		AccountId:      e.AccountID,
		Uid:            e.UID,
		Summary:        e.Summary,
		StartAt:        tsFrom(e.StartAt),
		EndAt:          tsFromPtr(e.EndAt),
		StartTimeZone:  e.StartTZ,
		EndTimeZone:    e.EndTZ,
		AllDay:         e.AllDay,
		Location:       e.Location,
		Description:    e.Description,
		RecurrenceRule: e.RecurrenceRule,
		Ical:           e.ICal,
		UpdatedAt:      tsFrom(e.UpdatedAt),
	}
}

// pageToken encodes a list offset; opaque to clients.
func pageToken(offset int32) string {
	return fmt.Sprintf("o%d", offset)
}

func parsePageToken(s string) (int32, error) {
	if s == "" {
		return 0, nil
	}
	var n int32
	if _, err := fmt.Sscanf(s, "o%d", &n); err != nil || n < 0 {
		return 0, status.Error(codes.InvalidArgument, "invalid page_token")
	}
	return n, nil
}
