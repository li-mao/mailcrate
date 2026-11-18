package mail

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/deliveryqueue"
	"github.com/limao/mailcrate/internal/domain"
)

var testQuotaPolicy = domain.QuotaPolicy{MailboxHourlyBase: 15, MailboxDailyUnitBase: 100, MaxSendingMultiplier: 2}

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

type recordingDeliveryQueue struct {
	jobs []deliveryqueue.Job
	err  error
}

func (q *recordingDeliveryQueue) Enqueue(_ context.Context, job deliveryqueue.Job) error {
	if q.err != nil {
		return q.err
	}
	q.jobs = append(q.jobs, job)
	return nil
}

func (q *recordingDeliveryQueue) Consume(context.Context, deliveryqueue.Handler) error { return nil }

func TestDeliverEnqueuesInsteadOfWritingWhenQueueEnabled(t *testing.T) {
	repository := &memoryRepository{accounts: map[string]Account{
		"sender@mail.test": {MailboxID: "sender", BatchID: "batch-1", Address: "sender@mail.test"},
		"one@mail.test":    {MailboxID: "one", BatchID: "batch-1", Address: "one@mail.test"},
	}, quota: formalQuota(1, 1)}
	queue := &recordingDeliveryQueue{}
	service := NewService(repository, &fakeQuotaStore{reserved: true}, fixedNow(), testQuotaPolicy)
	service.WithDeliveryQueue(queue)
	if err := service.Deliver(context.Background(), repository.accounts["sender@mail.test"], "sender@mail.test", []string{"one@mail.test"}, []byte("Subject: queued\r\n\r\nbody")); err != nil {
		t.Fatal(err)
	}
	if len(repository.deliveries) != 0 || len(queue.jobs) != 1 {
		t.Fatalf("deliveries=%d jobs=%d, want 0/1", len(repository.deliveries), len(queue.jobs))
	}
	job := queue.jobs[0]
	if job.ID == "" || job.BatchID != "batch-1" || job.QuotaAmount != 1 || len(job.QuotaKeys) == 0 {
		t.Fatalf("queued job = %#v", job)
	}
	if err := service.ProcessQueuedDelivery(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if len(repository.deliveries) != 1 || repository.deliveries[0].ID != job.ID {
		t.Fatalf("processed deliveries = %#v", repository.deliveries)
	}
}

func TestQueuedDeliveryTerminalFailureReleasesQuota(t *testing.T) {
	repository := &memoryRepository{storeErr: errors.New("storage unavailable")}
	quotaStore := &fakeQuotaStore{}
	service := NewService(repository, quotaStore, fixedNow(), testQuotaPolicy)
	job := deliveryqueue.Job{ID: "job-1", BatchID: "batch-1", Sender: "sender@mail.test", Recipients: []string{"one@mail.test"}, QuotaKeys: []string{"key"}, QuotaAmount: 1, Attempts: deliveryqueue.MaxRetries}
	if err := service.ProcessQueuedDelivery(context.Background(), job); err == nil {
		t.Fatal("expected terminal failure")
	}
	if len(quotaStore.releasedAmounts) != 1 || quotaStore.releasedAmounts[0] != 1 {
		t.Fatalf("released amounts = %v", quotaStore.releasedAmounts)
	}
}

func TestQueuedDeliveryDuplicateIsSuccess(t *testing.T) {
	repository := &memoryRepository{storeErr: ErrDuplicateDelivery}
	service := NewService(repository, &fakeQuotaStore{}, fixedNow(), testQuotaPolicy)
	job := deliveryqueue.Job{ID: "job-1", BatchID: "batch-1", Sender: "sender@mail.test", Recipients: []string{"one@mail.test"}, Attempts: deliveryqueue.MaxRetries}
	if err := service.ProcessQueuedDelivery(context.Background(), job); err != nil {
		t.Fatalf("duplicate delivery error = %v", err)
	}
}

type allowQuotaStore struct{}

func (allowQuotaStore) ReserveQuota(context.Context, []string, []int64, int64, []time.Duration) (bool, error) {
	return true, nil
}
func (allowQuotaStore) ReleaseQuota(context.Context, []string, int64) error { return nil }

func TestDeliverSerializesConcurrentStoreWrites(t *testing.T) {
	accounts := make(map[string]Account, 8)
	for index := 0; index < 4; index++ {
		sender := fmt.Sprintf("sender-%d@mail.test", index)
		recipient := fmt.Sprintf("recipient-%d@mail.test", index)
		accounts[sender] = Account{MailboxID: sender, BatchID: "batch-1", Address: sender}
		accounts[recipient] = Account{MailboxID: recipient, BatchID: "batch-1", Address: recipient}
	}
	repository := &memoryRepository{accounts: accounts, quota: formalQuota(1, 2), storeDelay: 20 * time.Millisecond}
	service := NewService(repository, allowQuotaStore{}, fixedNow(), testQuotaPolicy)
	var group sync.WaitGroup
	for index := 0; index < 4; index++ {
		index := index
		group.Add(1)
		go func() {
			defer group.Done()
			sender := fmt.Sprintf("sender-%d@mail.test", index)
			recipient := fmt.Sprintf("recipient-%d@mail.test", index)
			if err := service.Deliver(context.Background(), accounts[sender], sender, []string{recipient}, []byte("Subject: concurrent\r\n\r\nhello")); err != nil {
				t.Errorf("Deliver(%d) error = %v", index, err)
			}
		}()
	}
	group.Wait()
	repository.mu.Lock()
	defer repository.mu.Unlock()
	if len(repository.deliveries) != 4 || repository.maxActive != 1 {
		t.Fatalf("deliveries=%d maxConcurrentStoreWrites=%d, want 4/1", len(repository.deliveries), repository.maxActive)
	}
}

type memoryRepository struct {
	accounts   map[string]Account
	deliveries []Delivery
	quota      BatchQuota
	storeErr   error

	mu         sync.Mutex
	storeDelay time.Duration
	active     int
	maxActive  int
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
	r.mu.Lock()
	r.active++
	if r.active > r.maxActive {
		r.maxActive = r.active
	}
	r.mu.Unlock()
	if r.storeDelay > 0 {
		time.Sleep(r.storeDelay)
	}
	r.mu.Lock()
	r.deliveries = append(r.deliveries, delivery)
	r.active--
	r.mu.Unlock()
	return nil
}

func (r *memoryRepository) BatchQuota(_ context.Context, _ string, _ time.Time) (BatchQuota, error) {
	return r.quota, nil
}

func fixedNow() func() time.Time {
	return func() time.Time { return time.Date(2026, time.August, 1, 0, 0, 0, 0, time.UTC) }
}
