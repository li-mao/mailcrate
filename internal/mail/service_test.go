package mail

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/domain"
)

var testQuotaPolicy = domain.QuotaPolicy{MailboxHourlyBase: 15, MailboxDailyUnitBase: 100, MaxSendingMultiplier: 3}

func TestAuthenticateRejectsWrongPassword(t *testing.T) {
	hash, err := domain.Hash("correct-password")
	if err != nil {
		t.Fatal(err)
	}
	repository := &memoryRepository{accounts: map[string]Account{
		"sender@mail.test": {MailboxID: "sender", BatchID: "batch-1", Address: "sender@mail.test", PasswordHash: hash},
	}}
	service := NewService(repository, &fakeQuotaStore{reserved: true}, fixedNow(), testQuotaPolicy)

	if _, err := service.Authenticate(context.Background(), "sender@mail.test", "wrong-password"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("Authenticate error = %v, want invalid credentials", err)
	}
}

func TestDeliverRejectsEnvelopeSenderDifferentFromAuthenticatedMailbox(t *testing.T) {
	repository := &memoryRepository{accounts: map[string]Account{
		"sender@mail.test":    {MailboxID: "sender", BatchID: "batch-1", Address: "sender@mail.test"},
		"recipient@mail.test": {MailboxID: "recipient", BatchID: "batch-1", Address: "recipient@mail.test"},
	}}
	service := NewService(repository, &fakeQuotaStore{reserved: true}, fixedNow(), testQuotaPolicy)

	err := service.Deliver(context.Background(), repository.accounts["sender@mail.test"], "other@mail.test", []string{"recipient@mail.test"}, []byte("Subject: test\r\n\r\nhello"))
	if !errors.Is(err, ErrSenderMismatch) {
		t.Fatalf("Deliver error = %v, want sender mismatch", err)
	}
}

func TestDeliverStoresMessageForRecipientsInSameBatch(t *testing.T) {
	repository := &memoryRepository{accounts: map[string]Account{
		"sender@mail.test": {MailboxID: "sender", BatchID: "batch-1", Address: "sender@mail.test"},
		"one@mail.test":    {MailboxID: "one", BatchID: "batch-1", Address: "one@mail.test"},
		"two@mail.test":    {MailboxID: "two", BatchID: "batch-1", Address: "two@mail.test"},
	}, quota: trialQuota()}
	service := NewService(repository, &fakeQuotaStore{reserved: true}, fixedNow(), testQuotaPolicy)
	raw := []byte("Subject: test\r\n\r\nhello")

	err := service.Deliver(context.Background(), repository.accounts["sender@mail.test"], "sender@mail.test", []string{"one@mail.test", "two@mail.test"}, raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(repository.deliveries) != 1 || len(repository.deliveries[0].Recipients) != 2 || string(repository.deliveries[0].Raw) != string(raw) {
		t.Fatalf("deliveries = %#v", repository.deliveries)
	}
}

func TestDeliverRejectsRecipientFromAnotherBatch(t *testing.T) {
	repository := &memoryRepository{accounts: map[string]Account{
		"sender@mail.test": {MailboxID: "sender", BatchID: "batch-1", Address: "sender@mail.test"},
		"other@mail.test":  {MailboxID: "other", BatchID: "batch-2", Address: "other@mail.test"},
	}}
	service := NewService(repository, &fakeQuotaStore{reserved: true}, fixedNow(), testQuotaPolicy)

	err := service.Deliver(context.Background(), repository.accounts["sender@mail.test"], "sender@mail.test", []string{"other@mail.test"}, []byte("Subject: test\r\n\r\nhello"))
	if !errors.Is(err, ErrRecipientNotAllowed) || len(repository.deliveries) != 0 {
		t.Fatalf("Deliver error = %v, deliveries = %#v", err, repository.deliveries)
	}
}

func TestDeliverAcceptsMessageWithAttachment(t *testing.T) {
	repository := &memoryRepository{accounts: map[string]Account{
		"sender@mail.test": {MailboxID: "sender", BatchID: "batch-1", Address: "sender@mail.test"},
		"one@mail.test":    {MailboxID: "one", BatchID: "batch-1", Address: "one@mail.test"},
	}}
	repository.quota = trialQuota()
	service := NewService(repository, &fakeQuotaStore{reserved: true}, fixedNow(), testQuotaPolicy)
	raw := []byte("Content-Type: multipart/mixed; boundary=x\r\n\r\n--x\r\nContent-Type: text/plain\r\n\r\nhello\r\n--x\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"doc.pdf\"\r\n\r\nPDF\r\n--x--\r\n")

	err := service.Deliver(context.Background(), repository.accounts["sender@mail.test"], "sender@mail.test", []string{"one@mail.test"}, raw)
	if err != nil || len(repository.deliveries) != 1 {
		t.Fatalf("Deliver error = %v, deliveries = %#v, want one accepted delivery", err, repository.deliveries)
	}
}

func TestDeliverAcceptsManySameBatchRecipients(t *testing.T) {
	accounts := map[string]Account{
		"sender@mail.test": {MailboxID: "sender", BatchID: "batch-1", Address: "sender@mail.test"},
	}
	for index := 1; index <= 5; index++ {
		address := fmt.Sprintf("r%d@mail.test", index)
		accounts[address] = Account{MailboxID: fmt.Sprintf("r%d", index), BatchID: "batch-1", Address: address}
	}
	repository := &memoryRepository{accounts: accounts}
	repository.quota = trialQuota()
	quotaStore := &fakeQuotaStore{reserved: true}
	service := NewService(repository, quotaStore, fixedNow(), testQuotaPolicy)

	err := service.Deliver(context.Background(), accounts["sender@mail.test"], "sender@mail.test",
		[]string{"r1@mail.test", "r2@mail.test", "r3@mail.test", "r4@mail.test", "r5@mail.test"},
		[]byte("Subject: fan out\r\n\r\nhello"))
	if err != nil {
		t.Fatalf("Deliver error = %v, want accepted", err)
	}
	if len(repository.deliveries) != 1 {
		t.Fatalf("deliveries = %d, want 1", len(repository.deliveries))
	}
	if len(quotaStore.amounts) != 1 || quotaStore.amounts[0] != 5 {
		t.Fatalf("reserved amounts = %v, want [5] for five recipients", quotaStore.amounts)
	}
}

type memoryRepository struct {
	accounts      map[string]Account
	deliveries    []Delivery
	quota         BatchQuota
	storeErr      error
	liveBatches   []BatchQuota
	usageLifetime int
	usageDay      int
}

func (r *memoryRepository) LookupMailbox(_ context.Context, address string, _ time.Time) (Account, error) {
	account, ok := r.accounts[address]
	if !ok {
		return Account{}, ErrInvalidCredentials
	}
	return account, nil
}

func (r *memoryRepository) StoreDelivery(_ context.Context, delivery Delivery) error {
	if r.storeErr != nil {
		return r.storeErr
	}
	r.deliveries = append(r.deliveries, delivery)
	return nil
}

func (r *memoryRepository) BatchQuota(_ context.Context, _ string, _ time.Time) (BatchQuota, error) {
	return r.quota, nil
}

func (r *memoryRepository) ListLiveBatches(_ context.Context, _ time.Time) ([]BatchQuota, error) {
	return r.liveBatches, nil
}

func (r *memoryRepository) QuotaUsage(_ context.Context, _ string, _ time.Time) (int, int, error) {
	return r.usageLifetime, r.usageDay, nil
}

func fixedNow() func() time.Time {
	return func() time.Time { return time.Date(2026, time.August, 1, 0, 0, 0, 0, time.UTC) }
}
