package notifications

import (
	"context"
	"slices"
	"time"

	"github.com/aramyants/omnichannel-booking-assistant/internal/domain/booking"
	"github.com/google/uuid"
)

// RetryAfterError describes a temporary refusal known to have caused no delivery.
// Reason is a fixed diagnostic label supplied by the adapter, never provider text.
type RetryAfterError struct {
	After  time.Duration
	Reason string
}

func (e *RetryAfterError) Error() string { return e.Reason }

func reviewID(recordID string) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte("emotion:postvisit-review:"+recordID)).String()
}

func reviewExpiry(snap Snapshot) time.Time {
	return snap.Booking.StartsAt.Add(snap.Booking.Duration + 48*time.Hour)
}

func (s *Service) reviewEligible(snap Snapshot) bool {
	end := snap.Booking.StartsAt.Add(snap.Booking.Duration)
	return !s.ReviewRequestsSince.IsZero() && snap.Attended && snap.Booking.Status != booking.StatusCancelled &&
		!snap.Booking.StartsAt.IsZero() && snap.Booking.Duration > 0 && !end.Before(s.ReviewRequestsSince) &&
		s.now().Before(reviewExpiry(snap))
}

func reviewDue(snap Snapshot) time.Time {
	return reviewWindow(snap.Booking.StartsAt.Add(snap.Booking.Duration + 2*time.Hour))
}

func reviewWindow(at time.Time) time.Time {
	// Do not ask for feedback during the visit or in the middle of the night.
	local := time.FixedZone("Asia/Yerevan", 4*60*60)
	due := at.In(local)
	if due.Hour() >= 20 {
		due = time.Date(due.Year(), due.Month(), due.Day()+1, 10, 0, 0, 0, local)
	} else if due.Hour() < 10 {
		due = time.Date(due.Year(), due.Month(), due.Day(), 10, 0, 0, 0, local)
	}
	return due.UTC()
}

// Attendance changes are administrative updates, not booking confirmations.
// Queue independently of semantic confirmation deduplication. One deterministic
// record ID and the existing durable provider intent prevent duplicate requests.
func (s *Service) queueReviewRequest(ctx context.Context, recordID string, snap Snapshot) error {
	if !s.reviewEligible(snap) {
		return nil
	}
	id := reviewID(recordID)
	var due time.Time
	key := Key("event", id)
	err := s.Repo.TransactNotifications(ctx, []string{key}, func(rows map[string]*Entry) error {
		due = time.Time{}
		row := rows[key]
		if row.Kind != "" && (row.State == "done" || !row.LeaseUntil.IsZero()) {
			return nil
		}
		fp := fingerprint(snap)
		if row.Notice.Fingerprint == fp && !row.NextLookupAt.IsZero() {
			// A duplicate attendance event also repairs task enqueue failure.
			due = row.NextLookupAt
			return nil
		}
		due = reviewDue(snap)
		*row = Entry{Kind: "event", State: "prepared", Event: Event{ID: id, RecordID: recordID, Status: "review", ReceivedAt: s.now()},
			Notice: Notice{ID: id, Snapshot: snap, Purpose: ReviewRequest, Fingerprint: fp}, NextLookupAt: due, UpdatedAt: s.now()}
		return nil
	})
	if err != nil || due.IsZero() {
		return err
	}
	return s.scheduleReview(ctx, id, due)
}

func (s *Service) scheduleReview(ctx context.Context, id string, due time.Time) error {
	taskID := Key("native", id+":"+due.UTC().Format(time.RFC3339Nano))
	return s.Scheduler.ScheduleNotification(ctx, taskID, id, due)
}

func (s *Service) holdReviewOutsideWindow(ctx context.Context, id, key, owner string, snap Snapshot) (bool, error) {
	// Tasks, recovery and fallbacks can run late. Check the dispatch time too.
	now := s.now()
	due := reviewWindow(now)
	if !due.Before(reviewExpiry(snap)) {
		return true, s.finish(ctx, key, owner, "review_ineligible_or_expired")
	}
	if !due.After(now) {
		return false, nil
	}
	if err := s.Repo.TransactNotifications(ctx, []string{key}, func(rows map[string]*Entry) error {
		if rows[key].LeaseOwner != owner {
			return ErrBusy
		}
		rows[key].NextLookupAt = due
		return nil
	}); err != nil {
		return true, err
	}
	return true, s.scheduleReview(ctx, id, due)
}

// Only the current lease holder may release its own definitively unsent studio
// account intent. Earlier channel attempts and all ambiguous sends stay fenced.
func (s *Service) deferReview(ctx context.Context, id, key, deliveryKey, owner string, after time.Duration, alternatives []Target) (bool, error) {
	const route = "telegram_account"
	now := s.now()
	var due time.Time
	var delivered bool
	// A pre-send deadline can cancel the caller. Persist the known result before
	// scheduling; prepared events survive a crash or a Cloud Tasks outage.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := s.Repo.TransactNotifications(saveCtx, []string{key, deliveryKey}, func(rows map[string]*Entry) error {
		due = time.Time{}
		delivered = false
		event, delivery := rows[key], rows[deliveryKey]
		last := len(delivery.Attempted) - 1
		if event.LeaseOwner != owner || !event.LeaseUntil.After(now) || event.State != "prepared" ||
			delivery.State != "sending" || delivery.Outcome != "uncertain_"+route || last < 0 || delivery.Attempted[last] != route {
			return ErrBusy
		}
		if (delivery.ProviderState == "delivered" || delivery.ProviderState == "read") && slices.Contains(delivery.Attempted[:last], string(WhatsApp)) {
			// A corrected receipt arrived while this provably unsent fallback
			// was in flight. The customer has already received the review.
			delivered = true
			event.State, event.Outcome, event.UpdatedAt = "done", "accepted_whatsapp", now
			delivery.Attempted = delivery.Attempted[:last]
			delivery.State, delivery.Outcome, delivery.UpdatedAt = "done", "accepted_whatsapp", now
			return nil
		}
		if event.ReviewRetries >= 6 {
			return nil
		}
		// A ready, untried fallback can take over after one deferred attempt.
		for _, target := range alternatives {
			if event.ReviewRetries > 0 && !slices.Contains(delivery.Attempted, string(target.Channel)) {
				return nil
			}
		}
		// Spread morning appointments sharing the studio's single account lease.
		eventUUID, _ := uuid.Parse(id)
		backoff := time.Minute << event.ReviewRetries
		jitter := time.Duration(eventUUID[0]%30) * time.Second
		next := reviewWindow(now.Add(max(after, backoff)).Add(jitter).Truncate(time.Second).Add(time.Second))
		if !next.Before(reviewExpiry(event.Notice.Snapshot)) {
			return nil
		}
		due = next
		event.ReviewRetries++
		event.Outcome, event.NextLookupAt, event.UpdatedAt = "deferred_"+route, due, now
		delivery.Attempted = delivery.Attempted[:last]
		delivery.State, delivery.Outcome, delivery.UpdatedAt = "retryable_rejection", "deferred_"+route, now
		return nil
	})
	if err != nil || due.IsZero() {
		return delivered, err
	}
	return true, s.scheduleReview(ctx, id, due)
}
