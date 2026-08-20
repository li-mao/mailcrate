package imapserver

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-message/textproto"
	"github.com/limao/mailcrate/internal/mail"
)

const maxMessageBytes = 16 * 1024

var validMailboxes = []string{"INBOX", "Sent", "Trash"}

func validMailbox(name string) bool {
	for _, candidate := range validMailboxes {
		if name == candidate {
			return true
		}
	}
	return false
}

func noSuchMailboxError() error {
	return &imap.Error{
		Type: imap.StatusResponseTypeNo,
		Code: imap.ResponseCodeTryCreate,
		Text: "No such mailbox",
	}
}

// session 实现 imapserver.Session 与 SessionMove，把每个命令翻译为
// Repository 调用。状态机（未认证/已认证/已选择）由库负责。
type session struct {
	service    *mail.Service
	repository Repository
	account    mail.Account
	selected   string
}

func newSession(service *mail.Service, repository Repository) *session {
	return &session{service: service, repository: repository}
}

func (s *session) Close() error { return nil }

func (s *session) Login(username, password string) error {
	account, err := s.service.Authenticate(context.Background(), username, password)
	if err != nil {
		return imapserver.ErrAuthFailed
	}
	s.account = account
	return nil
}

func (s *session) Select(name string, options *imap.SelectOptions) (*imap.SelectData, error) {
	if !validMailbox(name) {
		return nil, noSuchMailboxError()
	}
	messages, err := s.messages(name, MessageFields{UID: true, Flags: true})
	if err != nil {
		return nil, err
	}
	s.selected = name
	maxUID := uint32(0)
	firstUnseen := uint32(0)
	for index, message := range messages {
		if message.UID > maxUID {
			maxUID = message.UID
		}
		if firstUnseen == 0 && !contains(message.Flags, string(imap.FlagSeen)) {
			firstUnseen = uint32(index + 1)
		}
	}
	return &imap.SelectData{
		Flags:             nil,
		PermanentFlags:    []imap.Flag{imap.FlagSeen, imap.FlagDeleted},
		NumMessages:       uint32(len(messages)),
		NumRecent:         uint32(len(messages)),
		FirstUnseenSeqNum: firstUnseen,
		UIDNext:           imap.UID(maxUID + 1),
		UIDValidity:       1,
	}, nil
}

func (s *session) Unselect() error {
	s.selected = ""
	return nil
}

func (s *session) Create(name string, options *imap.CreateOptions) error {
	return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "Mailbox already exists"}
}

func (s *session) Delete(name string) error {
	return noSuchMailboxError()
}

func (s *session) Rename(name, newName string, options *imap.RenameOptions) error {
	return noSuchMailboxError()
}

func (s *session) Subscribe(name string) error   { return nil }
func (s *session) Unsubscribe(name string) error { return nil }

func (s *session) List(w *imapserver.ListWriter, ref string, patterns []string, options *imap.ListOptions) error {
	for _, name := range validMailboxes {
		matched := false
		for _, pattern := range patterns {
			if imapserver.MatchList(name, '/', ref, pattern) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		data := imap.ListData{Mailbox: name, Delim: '/'}
		if name == "Sent" {
			data.Attrs = append(data.Attrs, imap.MailboxAttrSent)
		}
		if name == "Trash" {
			data.Attrs = append(data.Attrs, imap.MailboxAttrTrash)
		}
		if options != nil && options.ReturnStatus != nil {
			status, err := s.statusData(name, options.ReturnStatus)
			if err != nil {
				return err
			}
			data.Status = status
		}
		if err := w.WriteList(&data); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) Status(name string, options *imap.StatusOptions) (*imap.StatusData, error) {
	if !validMailbox(name) {
		return nil, noSuchMailboxError()
	}
	return s.statusData(name, options)
}

func (s *session) statusData(name string, options *imap.StatusOptions) (*imap.StatusData, error) {
	data := imap.StatusData{Mailbox: name, UIDValidity: 1}
	if options == nil {
		return &data, nil
	}
	needsMessages := options.NumMessages || options.NumUnseen || options.NumRecent || options.UIDNext
	var messages []Message
	if needsMessages {
		var err error
		messages, err = s.messages(name, MessageFields{UID: true, Flags: true})
		if err != nil {
			return nil, err
		}
	}
	if options.NumMessages {
		num := uint32(len(messages))
		data.NumMessages = &num
	}
	if options.NumUnseen {
		unseen := uint32(0)
		for _, message := range messages {
			if !contains(message.Flags, string(imap.FlagSeen)) {
				unseen++
			}
		}
		data.NumUnseen = &unseen
	}
	if options.NumRecent {
		num := uint32(len(messages))
		data.NumRecent = &num
	}
	if options.UIDNext {
		maxUID := uint32(0)
		for _, message := range messages {
			if message.UID > maxUID {
				maxUID = message.UID
			}
		}
		data.UIDNext = imap.UID(maxUID + 1)
	}
	return &data, nil
}

func (s *session) Append(name string, r imap.LiteralReader, options *imap.AppendOptions) (*imap.AppendData, error) {
	if !validMailbox(name) {
		return nil, noSuchMailboxError()
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxMessageBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxMessageBytes {
		return nil, errors.New("message exceeds 16 KiB")
	}
	date := time.Now().UTC()
	var flags []string
	if options != nil {
		if !options.Time.IsZero() {
			date = options.Time
		}
		for _, flag := range options.Flags {
			flags = append(flags, string(flag))
		}
	}
	uid, err := s.repository.AppendMailboxMessage(context.Background(), s.account.MailboxID, name, raw, flags, date)
	if err != nil {
		return nil, err
	}
	return &imap.AppendData{UID: imap.UID(uid), UIDValidity: 1}, nil
}

func (s *session) Poll(w *imapserver.UpdateWriter, allowExpunge bool) error { return nil }

func (s *session) Idle(w *imapserver.UpdateWriter, stop <-chan struct{}) error {
	<-stop
	return nil
}

func (s *session) Expunge(w *imapserver.ExpungeWriter, uids *imap.UIDSet) error {
	messages, err := s.messages(s.selected, MessageFields{UID: true, Flags: true})
	if err != nil {
		return err
	}
	var toRemove []uint32
	var seqs []uint32
	for index, message := range messages {
		if !contains(message.Flags, string(imap.FlagDeleted)) {
			continue
		}
		if uids != nil && !uids.Contains(imap.UID(message.UID)) {
			continue
		}
		toRemove = append(toRemove, message.UID)
		seqs = append(seqs, uint32(index+1))
	}
	if len(toRemove) == 0 {
		return nil
	}
	if err := s.repository.ExpungeMailboxMessages(context.Background(), s.account.MailboxID, s.selected, toRemove, time.Now().UTC()); err != nil {
		return err
	}
	sort.Slice(seqs, func(i, j int) bool { return seqs[i] > seqs[j] })
	for _, seq := range seqs {
		if err := w.WriteExpunge(seq); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) Search(kind imapserver.NumKind, criteria *imap.SearchCriteria, options *imap.SearchOptions) (*imap.SearchData, error) {
	messages, err := s.messages(s.selected, MessageFields{UID: true, Flags: true})
	if err != nil {
		return nil, err
	}
	var data imap.SearchData
	var seqSet imap.SeqSet
	var uidSet imap.UIDSet
	for index, message := range messages {
		seq := uint32(index + 1)
		if !matchCriteria(message, seq, criteria) {
			continue
		}
		uidSet.AddNum(imap.UID(message.UID))
		var num uint32
		switch kind {
		case imapserver.NumKindSeq:
			seqSet.AddNum(seq)
			num = seq
		case imapserver.NumKindUID:
			num = message.UID
		}
		if data.Min == 0 || num < data.Min {
			data.Min = num
		}
		if data.Max == 0 || num > data.Max {
			data.Max = num
		}
		data.Count++
	}
	switch kind {
	case imapserver.NumKindSeq:
		data.All = seqSet
	case imapserver.NumKindUID:
		data.All = uidSet
	}
	return &data, nil
}

func matchCriteria(message Message, seq uint32, criteria *imap.SearchCriteria) bool {
	if criteria == nil {
		return true
	}
	for _, seqSet := range criteria.SeqNum {
		if !seqSet.Contains(seq) {
			return false
		}
	}
	for _, uidSet := range criteria.UID {
		if !uidSet.Contains(imap.UID(message.UID)) {
			return false
		}
	}
	for _, flag := range criteria.Flag {
		if !contains(message.Flags, string(flag)) {
			return false
		}
	}
	for _, flag := range criteria.NotFlag {
		if contains(message.Flags, string(flag)) {
			return false
		}
	}
	for _, not := range criteria.Not {
		if matchCriteria(message, seq, &not) {
			return false
		}
	}
	for _, pair := range criteria.Or {
		if !matchCriteria(message, seq, &pair[0]) && !matchCriteria(message, seq, &pair[1]) {
			return false
		}
	}
	return true
}

func (s *session) Fetch(w *imapserver.FetchWriter, numSet imap.NumSet, options *imap.FetchOptions) error {
	fields := MessageFields{UID: true}
	if options.Flags {
		fields.Flags = true
	}
	if options.InternalDate {
		fields.InternalDate = true
	}
	if options.RFC822Size {
		fields.Size = true
	}
	if options.Envelope || options.BodyStructure != nil || len(options.BodySection) > 0 {
		fields.Raw = true
	}
	messages, err := s.messages(s.selected, fields)
	if err != nil {
		return err
	}
	markSeen := false
	for _, section := range options.BodySection {
		if !section.Peek {
			markSeen = true
			break
		}
	}
	maxSeq := uint32(len(messages))
	maxUID := uint32(0)
	for _, message := range messages {
		if message.UID > maxUID {
			maxUID = message.UID
		}
	}
	var seenUIDs []uint32
	for index, stored := range messages {
		seq := uint32(index + 1)
		if !numSetContains(numSet, seq, stored.UID, maxSeq, maxUID) {
			continue
		}
		response := w.CreateMessage(seq)
		response.WriteUID(imap.UID(stored.UID))
		if options.Flags {
			response.WriteFlags(toIMAPFlags(stored.Flags))
		}
		if options.InternalDate {
			response.WriteInternalDate(stored.InternalDate)
		}
		if options.RFC822Size {
			size := int64(stored.Size)
			if size == 0 {
				size = int64(len(stored.Raw))
			}
			response.WriteRFC822Size(size)
		}
		if options.Envelope {
			response.WriteEnvelope(extractEnvelope(stored.Raw))
		}
		if options.BodyStructure != nil {
			response.WriteBodyStructure(imapserver.ExtractBodyStructure(bytes.NewReader(stored.Raw)))
		}
		for _, section := range options.BodySection {
			buf := imapserver.ExtractBodySection(bytes.NewReader(stored.Raw), section)
			writer := response.WriteBodySection(section, int64(len(buf)))
			if _, err := writer.Write(buf); err != nil {
				return err
			}
			if err := writer.Close(); err != nil {
				return err
			}
		}
		if err := response.Close(); err != nil {
			return err
		}
		if markSeen && !contains(stored.Flags, string(imap.FlagSeen)) {
			seenUIDs = append(seenUIDs, stored.UID)
		}
	}
	if len(seenUIDs) > 0 {
		if err := s.repository.UpdateMailboxMessageFlags(
			context.Background(), s.account.MailboxID, s.selected, seenUIDs,
			FlagsOpAdd, []string{string(imap.FlagSeen)}, time.Now().UTC(),
		); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) Store(w *imapserver.FetchWriter, numSet imap.NumSet, flags *imap.StoreFlags, options *imap.StoreOptions) error {
	messages, err := s.messages(s.selected, MessageFields{UID: true})
	if err != nil {
		return err
	}
	maxSeq := uint32(len(messages))
	maxUID := uint32(0)
	for _, message := range messages {
		if message.UID > maxUID {
			maxUID = message.UID
		}
	}
	var uids []uint32
	for index, message := range messages {
		if numSetContains(numSet, uint32(index+1), message.UID, maxSeq, maxUID) {
			uids = append(uids, message.UID)
		}
	}
	if len(uids) == 0 {
		return nil
	}
	var op FlagsOp
	switch flags.Op {
	case imap.StoreFlagsSet:
		op = FlagsOpSet
	case imap.StoreFlagsAdd:
		op = FlagsOpAdd
	case imap.StoreFlagsDel:
		op = FlagsOpDel
	default:
		return errors.New("unknown STORE flag operation")
	}
	flagStrings := make([]string, 0, len(flags.Flags))
	for _, flag := range flags.Flags {
		flagStrings = append(flagStrings, string(flag))
	}
	if err := s.repository.UpdateMailboxMessageFlags(
		context.Background(), s.account.MailboxID, s.selected, uids, op, flagStrings, time.Now().UTC(),
	); err != nil {
		return err
	}
	if !flags.Silent {
		return s.Fetch(w, numSet, &imap.FetchOptions{Flags: true})
	}
	return nil
}

func (s *session) Copy(numSet imap.NumSet, dest string) (*imap.CopyData, error) {
	if !validMailbox(dest) {
		return nil, noSuchMailboxError()
	}
	uids, sourceSet, err := s.resolveUIDs(numSet)
	if err != nil {
		return nil, err
	}
	if len(uids) == 0 {
		return &imap.CopyData{UIDValidity: 1}, nil
	}
	newUIDs, err := s.repository.CopyMailboxMessages(
		context.Background(), s.account.MailboxID, s.selected, uids, dest, time.Now().UTC(),
	)
	if err != nil {
		return nil, err
	}
	return &imap.CopyData{UIDValidity: 1, SourceUIDs: sourceSet, DestUIDs: toUIDSet(newUIDs)}, nil
}

func (s *session) Move(w *imapserver.MoveWriter, numSet imap.NumSet, dest string) error {
	if !validMailbox(dest) {
		return noSuchMailboxError()
	}
	messages, err := s.messages(s.selected, MessageFields{UID: true})
	if err != nil {
		return err
	}
	maxSeq := uint32(len(messages))
	maxUID := uint32(0)
	for _, message := range messages {
		if message.UID > maxUID {
			maxUID = message.UID
		}
	}
	type entry struct {
		seq uint32
		uid uint32
	}
	var matched []entry
	for index, message := range messages {
		seq := uint32(index + 1)
		if numSetContains(numSet, seq, message.UID, maxSeq, maxUID) {
			matched = append(matched, entry{seq: seq, uid: message.UID})
		}
	}
	if len(matched) == 0 {
		return nil
	}
	uids := make([]uint32, 0, len(matched))
	sourceSet := imap.UIDSet{}
	for _, e := range matched {
		uids = append(uids, e.uid)
		sourceSet.AddNum(imap.UID(e.uid))
	}
	newUIDs, err := s.repository.MoveMailboxMessages(
		context.Background(), s.account.MailboxID, s.selected, uids, dest, time.Now().UTC(),
	)
	if err != nil {
		return err
	}
	if err := w.WriteCopyData(&imap.CopyData{
		UIDValidity: 1, SourceUIDs: sourceSet, DestUIDs: toUIDSet(newUIDs),
	}); err != nil {
		return err
	}
	sort.Slice(matched, func(i, j int) bool { return matched[i].seq > matched[j].seq })
	for _, e := range matched {
		if err := w.WriteExpunge(e.seq); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) messages(folder string, fields MessageFields) ([]Message, error) {
	return s.repository.ListMailboxMessages(context.Background(), s.account.MailboxID, folder, fields)
}

func (s *session) resolveUIDs(numSet imap.NumSet) ([]uint32, imap.UIDSet, error) {
	messages, err := s.messages(s.selected, MessageFields{UID: true})
	if err != nil {
		return nil, nil, err
	}
	maxSeq := uint32(len(messages))
	maxUID := uint32(0)
	for _, message := range messages {
		if message.UID > maxUID {
			maxUID = message.UID
		}
	}
	uids := make([]uint32, 0, len(messages))
	set := imap.UIDSet{}
	for index, message := range messages {
		if numSetContains(numSet, uint32(index+1), message.UID, maxSeq, maxUID) {
			uids = append(uids, message.UID)
			set.AddNum(imap.UID(message.UID))
		}
	}
	return uids, set, nil
}

// numSetContains 判断 seq/uid 是否命中 numSet，并把动态端点 0（代表最大
// 序号/UID）解析为当前邮箱的实际最大值。
func numSetContains(numSet imap.NumSet, seq, uid, maxSeq, maxUID uint32) bool {
	switch set := numSet.(type) {
	case imap.SeqSet:
		for index := range set {
			if set[index].Start == 0 {
				set[index].Start = maxSeq
			}
			if set[index].Stop == 0 {
				set[index].Stop = maxSeq
			}
		}
		return set.Contains(seq)
	case imap.UIDSet:
		for index := range set {
			if uint32(set[index].Start) == 0 {
				set[index].Start = imap.UID(maxUID)
			}
			if uint32(set[index].Stop) == 0 {
				set[index].Stop = imap.UID(maxUID)
			}
		}
		return set.Contains(imap.UID(uid))
	default:
		return false
	}
}

func toIMAPFlags(flags []string) []imap.Flag {
	converted := make([]imap.Flag, 0, len(flags))
	for _, flag := range flags {
		converted = append(converted, imap.Flag(flag))
	}
	return converted
}

func toUIDSet(uids []uint32) imap.UIDSet {
	set := imap.UIDSet{}
	for _, uid := range uids {
		set.AddNum(imap.UID(uid))
	}
	return set
}

func extractEnvelope(raw []byte) *imap.Envelope {
	header, err := readHeader(raw)
	if err != nil {
		return nil
	}
	return imapserver.ExtractEnvelope(header)
}

func readHeader(raw []byte) (textproto.Header, error) {
	reader := bufio.NewReader(bytes.NewReader(raw))
	return textproto.ReadHeader(reader)
}

func contains(values []string, candidate string) bool {
	for _, value := range values {
		if strings.EqualFold(value, candidate) {
			return true
		}
	}
	return false
}
