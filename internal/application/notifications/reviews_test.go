package notifications

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/aramyants/omnichannel-booking-assistant/internal/domain/booking"
)

func TestPostvisitReviewWaitsForAttendedVisitAndDeduplicates(t *testing.T) {
	s, repo, reader, sender := notificationFixture(t)
	now := s.now()
	s.ReviewRequestsSince = now
	ingestAndDeliver(t, s, "create")
	if row := repo.rows[Key("event", reviewID("42"))]; row.Kind != "" {
		t.Fatal("unattended appointment queued a request")
	}
	reader.snapshot.Attended = true
	ingestAndDeliver(t, s, "update")
	id := reviewID("42")
	row := repo.rows[Key("event", id)]
	if row.State != "prepared" || row.Notice.Purpose != ReviewRequest {
		t.Fatalf("attendance-only update did not queue feedback: %+v", row)
	}
	if err := s.Deliver(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if len(sender.channels) != 1 {
		t.Fatal("feedback sent before due time")
	}
	now = row.NextLookupAt.Add(time.Minute)
	s.Now = func() time.Time { return now }
	if err := s.Deliver(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	ingestAndDeliver(t, s, "update")
	if err := s.Deliver(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if len(sender.channels) != 2 || sender.channels[1] != Telegram {
		t.Fatalf("expected confirmation and one feedback request: %v", sender.channels)
	}
}

type reviewSenderFunc func(Target) (bool, error)

func (f reviewSenderFunc) SendNotification(_ context.Context, target Target, _ Notice, _ string) (bool, error) {
	return f(target)
}

func studioReviewFixture(t *testing.T) (*Service, *testRepository, *testReader, *time.Time, string) {
	t.Helper()
	s, repo, reader, _ := notificationFixture(t)
	now := s.now()
	s.Now = func() time.Time { return now }
	s.ReviewRequestsSince, s.TelegramAccount = now, true
	delete(repo.rows, Key("telegram_phone", reader.snapshot.Phone))
	if err := s.AllowPhone(t.Context(), reader.snapshot.Phone, "en"); err != nil {
		t.Fatal(err)
	}
	reader.snapshot.Attended = true
	id := reviewID("42")
	if err := s.queueReviewRequest(t.Context(), "42", reader.snapshot); err != nil {
		t.Fatal(err)
	}
	now = repo.rows[Key("event", id)].NextLookupAt
	return s, repo, reader, &now, id
}

func TestProvenUnsentStudioReviewSurvivesEnqueueFailureAndDuplicateAttendance(t *testing.T) {
	s, repo, reader, now, id := studioReviewFixture(t)
	key, ledger := Key("event", id), Key("delivery", "42:"+id)
	scheduler := &recoveryScheduler{fail: map[string]bool{id: true}}
	s.Scheduler = scheduler
	attempts := 0
	s.Sender = reviewSenderFunc(func(target Target) (bool, error) {
		attempts++
		if !target.StudioAccount {
			t.Fatal("unexpected route")
		}
		if attempts == 1 {
			return true, &RetryAfterError{After: 20 * time.Minute, Reason: "cooldown"}
		}
		return false, nil
	})
	if err := s.Deliver(t.Context(), id); err == nil {
		t.Fatal("enqueue failure was lost")
	}
	deferred := repo.rows[key]
	if deferred.State != "prepared" || deferred.NextLookupAt.Before(now.Add(20*time.Minute)) ||
		deferred.ReviewRetries != 1 || len(repo.rows[ledger].Attempted) != 0 {
		t.Fatalf("retry was not durably deferred: state=%s due=%v attempts=%v", deferred.State, deferred.NextLookupAt, repo.rows[ledger].Attempted)
	}
	scheduler.fail = nil
	if err := s.queueReviewRequest(t.Context(), "42", reader.snapshot); err != nil {
		t.Fatal(err)
	}
	if err := s.Deliver(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if got := repo.rows[key]; got.NextLookupAt != deferred.NextLookupAt || got.ReviewRetries != 1 || attempts != 1 {
		t.Fatal("duplicate or early task bypassed cooldown")
	}
	*now = deferred.NextLookupAt
	scheduler.events = nil
	if err := s.Reconcile(t.Context()); err != nil || !slices.Contains(scheduler.events, id) {
		t.Fatalf("recovery did not find durable review: %v", err)
	}
	for range 2 {
		if err := s.Deliver(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	if attempts != 2 || repo.rows[key].Outcome != "accepted_telegram_account" || !slices.Equal(repo.rows[ledger].Attempted, []string{"telegram_account"}) {
		t.Fatal("expected one definitive refusal and one accepted review")
	}
}

func TestDeferredStudioReviewRechecksCurrentVisitAndWithdrawal(t *testing.T) {
	for _, scenario := range []string{"withdrawal", "attendance_removed", "expired", "late_task"} {
		t.Run(scenario, func(t *testing.T) {
			s, repo, reader, now, id := studioReviewFixture(t)
			key := Key("event", id)
			attempts := 0
			s.Sender = reviewSenderFunc(func(Target) (bool, error) {
				attempts++
				return true, &RetryAfterError{Reason: "busy"}
			})
			// An evening rejection must not schedule an overnight retry.
			*now = time.Date(now.Year(), now.Month(), now.Day(), 15, 59, 59, 0, time.UTC)
			if err := s.Deliver(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			want := time.Date(now.Year(), now.Month(), now.Day()+1, 6, 0, 0, 0, time.UTC)
			if got := repo.rows[key].NextLookupAt; !got.Equal(want) {
				t.Fatalf("quiet-hours retry=%v, want %v", got, want)
			}
			*now = want
			switch scenario {
			case "withdrawal":
				if err := s.BlockPhone(t.Context(), reader.snapshot.Phone); err != nil {
					t.Fatal(err)
				}
			case "attendance_removed":
				reader.snapshot.Attended = false
			case "expired":
				*now = reviewExpiry(reader.snapshot)
			case "late_task":
				*now = want.Add(10 * time.Hour) // 20:00 local; next morning is past expiry.
			}
			if err := s.Deliver(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if attempts != 1 || repo.rows[key].State != "done" {
				t.Fatalf("invalid retry: attempts=%d state=%s", attempts, repo.rows[key].State)
			}
		})
	}
}

func TestTemporaryStudioReviewRespectsLedgerAndFallback(t *testing.T) {
	for _, scenario := range []string{"fallback", "prior_rejection", "uncertain", "permanent", "stale_owner", "exhausted", "cooldown_beyond_expiry"} {
		t.Run(scenario, func(t *testing.T) {
			s, repo, _, now, id := studioReviewFixture(t)
			key, ledger := Key("event", id), Key("delivery", "42:"+id)
			s.WhatsAppTemplates["review_request:en"] = "approved"
			if scenario == "prior_rejection" {
				repo.rows["policy"] = Entry{Order: "whatsapp"}
			}
			if scenario == "exhausted" {
				delete(s.WhatsAppTemplates, "review_request:en")
			}
			var channels []Channel
			s.Sender = reviewSenderFunc(func(target Target) (bool, error) {
				channels = append(channels, target.Channel)
				if target.Channel == WhatsApp {
					if scenario == "prior_rejection" {
						return true, errors.New("permanent")
					}
					return false, nil
				}
				if scenario == "stale_owner" {
					row := repo.rows[key]
					row.LeaseOwner = "other-worker"
					repo.rows[key] = row
				}
				if scenario == "permanent" {
					return true, errors.New("restricted")
				}
				if scenario == "cooldown_beyond_expiry" {
					return true, &RetryAfterError{After: 48 * time.Hour, Reason: "cooldown"}
				}
				return scenario != "uncertain", &RetryAfterError{Reason: "busy"}
			})
			err := s.Deliver(t.Context(), id)
			if scenario == "stale_owner" {
				if !errors.Is(err, ErrBusy) || repo.rows[ledger].State != "sending" || len(repo.rows[ledger].Attempted) != 1 {
					t.Fatal("a stale worker released another worker's intent")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "fallback":
				*now = repo.rows[key].NextLookupAt
				if err := s.Deliver(t.Context(), id); err != nil || !slices.Equal(channels, []Channel{Telegram, Telegram, WhatsApp}) {
					t.Fatalf("eligible fallback after repeated refusal: %v %v", channels, err)
				}
			case "prior_rejection":
				*now = repo.rows[key].NextLookupAt
				if err := s.Deliver(t.Context(), id); err != nil || !slices.Equal(channels, []Channel{WhatsApp, Telegram, Telegram}) ||
					!slices.Equal(repo.rows[ledger].Attempted, []string{"whatsapp"}) {
					t.Fatalf("previous rejected route repeated or erased: %v %v", channels, err)
				}
			case "uncertain":
				if repo.rows[key].Outcome != "uncertain_telegram_account" || len(channels) != 1 {
					t.Fatal("ambiguous send retried or fell back")
				}
			case "exhausted":
				for range 7 {
					*now = repo.rows[key].NextLookupAt
					if err := s.Deliver(t.Context(), id); err != nil {
						t.Fatal(err)
					}
				}
				if len(channels) != 7 || repo.rows[key].Outcome != "rejected_telegram_account" {
					t.Fatal("retry loop was not bounded")
				}
			default:
				if repo.rows[key].State != "done" || !slices.Equal(channels, []Channel{Telegram, WhatsApp}) {
					t.Fatalf("eligible immediate fallback missing: %v", channels)
				}
			}
		})
	}
}

func TestCorrectedWhatsAppDeliveryStopsUnsentStudioReviewRetry(t *testing.T) {
	for _, receiptTiming := range []string{"during_studio_attempt", "while_deferred"} {
		t.Run(receiptTiming, func(t *testing.T) {
			s, repo, reader, now, id := studioReviewFixture(t)
			s.WhatsAppTemplates["review_request:en"] = "approved"
			repo.rows["policy"] = Entry{Order: "whatsapp"}
			report := func(status string) {
				t.Helper()
				if err := s.WhatsAppStatus(t.Context(), "native-booking:"+id, reader.snapshot.Phone, status); err != nil {
					t.Fatal(err)
				}
			}
			var attempts []Channel
			s.Sender = reviewSenderFunc(func(target Target) (bool, error) {
				attempts = append(attempts, target.Channel)
				if target.Channel == WhatsApp {
					return false, nil
				}
				if receiptTiming == "during_studio_attempt" {
					report("delivered")
				}
				return true, &RetryAfterError{Reason: "busy"}
			})
			if err := s.Deliver(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			report("failed")
			if err := s.Deliver(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if receiptTiming == "while_deferred" {
				report("delivered")
			}
			*now = now.Add(time.Hour)
			if err := s.Deliver(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if row := repo.rows[Key("event", id)]; !slices.Equal(attempts, []Channel{WhatsApp, Telegram}) || row.State != "done" || row.Outcome != "accepted_whatsapp" {
				t.Fatalf("corrected receipt did not finish review: attempts=%v state=%s outcome=%s", attempts, row.State, row.Outcome)
			}
		})
	}
}

func TestPostvisitReviewSuppressesInvalidVisits(t *testing.T) {
	for _, scenario := range []string{"historic", "cancelled", "no_show", "expired", "disabled", "rescheduled", "withdrawn"} {
		t.Run(scenario, func(t *testing.T) {
			s, repo, reader, sender := notificationFixture(t)
			now := s.now()
			s.ReviewRequestsSince = now
			reader.snapshot.Attended = true
			switch scenario {
			case "historic":
				s.ReviewRequestsSince = now.Add(24 * time.Hour)
			case "cancelled":
				reader.snapshot.Booking.Status = booking.StatusCancelled
			case "no_show":
				reader.snapshot.Attended = false
			case "expired":
				now = now.Add(72 * time.Hour)
				s.Now = func() time.Time { return now }
			case "disabled":
				s.ReviewRequestsSince = time.Time{}
			}
			if err := s.queueReviewRequest(context.Background(), "42", reader.snapshot); err != nil {
				t.Fatal(err)
			}
			row := repo.rows[Key("event", reviewID("42"))]
			if row.Kind != "" {
				now = row.NextLookupAt.Add(time.Minute)
				s.Now = func() time.Time { return now }
				if scenario == "rescheduled" {
					reader.snapshot.Booking.StartsAt = reader.snapshot.Booking.StartsAt.Add(24 * time.Hour)
				}
				if scenario == "withdrawn" {
					if err := s.BlockPhone(context.Background(), reader.snapshot.Phone); err != nil {
						t.Fatal(err)
					}
				}
				if err := s.Deliver(context.Background(), row.Event.ID); err != nil {
					t.Fatal(err)
				}
			}
			if len(sender.channels) != 0 {
				t.Fatalf("ineligible review sent: %v", sender.channels)
			}
		})
	}
}

func TestReviewRequestsNeverUseSMSOrRepeatUncertainSends(t *testing.T) {
	s, repo, reader, sender := notificationFixture(t)
	now := s.now()
	s.ReviewRequestsSince = now
	s.SMSReady = true
	sender.uncertain = true
	reader.snapshot.Attended = true
	if err := s.queueReviewRequest(context.Background(), "42", reader.snapshot); err != nil {
		t.Fatal(err)
	}
	id := reviewID("42")
	now = repo.rows[Key("event", id)].NextLookupAt.Add(time.Minute)
	s.Now = func() time.Time { return now }
	for i := 0; i < 2; i++ {
		_ = s.Deliver(context.Background(), id)
	}
	if len(sender.channels) != 1 || sender.channels[0] != Telegram {
		t.Fatalf("uncertain request retried or fell back: %v", sender.channels)
	}
	plan, err := Plan(Policy{Enabled: map[Channel]bool{SMS: true}}, Recipient{Phone: reader.snapshot.Phone}, ReviewRequest)
	if err != nil || len(plan) != 0 {
		t.Fatalf("SMS review plan: %v %v", plan, err)
	}
}

func TestEveningReviewWaitsUntilMorning(t *testing.T) {
	snap := Snapshot{Booking: booking.Booking{StartsAt: time.Date(2026, 11, 5, 17, 0, 0, 0, time.UTC), Duration: time.Hour}}
	want := time.Date(2026, 11, 6, 6, 0, 0, 0, time.UTC) // 10:00 Yerevan.
	if got := reviewDue(snap); !got.Equal(want) {
		t.Fatalf("due %v, want %v", got, want)
	}
}
