package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	domain "github.com/vishalyadav0987/notifykit/notification"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

// DeliveryPolicy holds the delivery tunables.
type DeliveryPolicy struct {
	MaxAttemptsPerCycle int           // default 5
	EmailTimeout        time.Duration // default 30s
	PushTimeout         time.Duration // default 20s
	HeartbeatInterval   time.Duration // default 1m (must be < lease)
	BaseRetryDelay      time.Duration // default 10s
	MaxRetryDelay       time.Duration // default 15m
}

func (p DeliveryPolicy) WithDefaults() DeliveryPolicy {
	if p.MaxAttemptsPerCycle <= 0 {
		p.MaxAttemptsPerCycle = 5
	}
	if p.EmailTimeout <= 0 {
		p.EmailTimeout = 30 * time.Second
	}
	if p.PushTimeout <= 0 {
		p.PushTimeout = 20 * time.Second
	}
	if p.HeartbeatInterval <= 0 {
		p.HeartbeatInterval = time.Minute
	}
	if p.BaseRetryDelay <= 0 {
		p.BaseRetryDelay = 10 * time.Second
	}
	if p.MaxRetryDelay <= 0 {
		p.MaxRetryDelay = 15 * time.Minute
	}
	return p
}

// ProviderResolver returns ONE project's adapters (no global fallback).
type ProviderResolver interface {
	Email(ctx context.Context, projectID string) (domain.EmailProvider, domain.ProviderRef, error)
	Push(ctx context.Context, projectID string) (domain.PushProvider, domain.ProviderRef, error)
}

// ProcessDeliveryUseCase processes one delivery of one project:
//
//  1. load (project_id, delivery_id) and reject stale tasks
//  2. atomically claim it with a processing token
//  3. resolve the project's provider for the channel (decrypt on demand)
//  4. record a PROCESSING attempt with the provider config id/version
//  5. send under a heartbeat that keeps the lease alive
//  6. classify errors: TRANSIENT → RETRYING (or DLQ when the cycle is
//     exhausted), PERMANENT → FAILED, AMBIGUOUS → UNKNOWN
//  7. success → ACCEPTED (provider accepted; not proof of inbox delivery)
type ProcessDeliveryUseCase struct {
	repo      domain.NotificationRepository
	providers ProviderResolver
	devices   domain.DeviceRepository
	policy    DeliveryPolicy
}

func NewProcessDeliveryUseCase(repo domain.NotificationRepository, providers ProviderResolver,
	devices domain.DeviceRepository, policy DeliveryPolicy) *ProcessDeliveryUseCase {
	return &ProcessDeliveryUseCase{repo: repo, providers: providers, devices: devices, policy: policy.WithDefaults()}
}

// Execute returns domain.ErrStaleDeliveryTask for tasks of an older retry
// cycle; callers acknowledge those without retrying.
func (uc *ProcessDeliveryUseCase) Execute(ctx context.Context, task DeliveryTask) error {
	start := time.Now()
	ctx = notiflog.With(ctx, "project_id", task.ProjectID, notiflog.KeyDeliveryID, task.DeliveryID,
		notiflog.KeyNotificationID, task.NotificationID, notiflog.KeyRetryCycle, task.RetryCycle)
	lg := notiflog.From(ctx)

	if err := task.Validate(); err != nil {
		return fmt.Errorf("invalid delivery task: %w", err)
	}

	// 1. Load inside the task's project only.
	delivery, err := uc.repo.GetDeliveryByID(ctx, task.ProjectID, task.DeliveryID)
	if err != nil {
		return fmt.Errorf("get delivery: %w", err)
	}
	lg = lg.With(notiflog.KeyChannel, delivery.Channel, notiflog.KeyUserID, delivery.UserID,
		notiflog.KeyRecipient, notiflog.MaskRecipient(string(delivery.Channel), delivery.Recipient))

	if err := ValidateDeliveryTask(delivery, task); err != nil {
		if errors.Is(err, domain.ErrStaleDeliveryTask) {
			lg.Warn("delivery.stale_task_ignored", "current_retry_cycle", delivery.RetryCycle)
		}
		return err
	}

	// 2. Claim.
	token := uuid.NewString()
	claimed, err := uc.repo.ClaimDelivery(ctx, task.ProjectID, delivery.ID, token, task.RetryCycle)
	if err != nil {
		return fmt.Errorf("claim delivery: %w", err)
	}
	if !claimed {
		lg.Info("delivery.claim_skipped", notiflog.KeyStatus, delivery.Status)
		return nil
	}

	n, err := uc.repo.GetNotificationByID(ctx, task.ProjectID, delivery.NotificationID)
	if err != nil {
		return fmt.Errorf("get notification: %w", err)
	}

	// 3. Resolve the project's provider. Resolution errors are provider
	// errors (not configured / disabled / credentials unavailable) and go
	// through the same classification as send errors.
	var (
		send func(context.Context) (string, error)
		ref  domain.ProviderRef
		rErr error
	)
	switch delivery.Channel {
	case domain.ChannelEmail:
		var p domain.EmailProvider
		p, ref, rErr = uc.providers.Email(ctx, task.ProjectID)
		send = func(c context.Context) (string, error) {
			c, cancel := context.WithTimeout(c, uc.policy.EmailTimeout)
			defer cancel()
			return "", p.Send(c, delivery.Recipient, n.EmailSubject, n.HTMLBody)
		}
	case domain.ChannelPush:
		var p domain.PushProvider
		p, ref, rErr = uc.providers.Push(ctx, task.ProjectID)
		send = func(c context.Context) (string, error) {
			c, cancel := context.WithTimeout(c, uc.policy.PushTimeout)
			defer cancel()
			return p.Send(c, domain.PushMessage{Token: delivery.Recipient, Title: n.Title, Body: n.Body, Data: pushData(n)})
		}
	default:
		rErr = domain.NewProviderError(domain.ProviderErrorPermanent, "INVALID_CHANNEL", "unsupported channel", nil)
	}
	if rErr != nil {
		if _, ok := domain.IsProviderError(rErr); !ok {
			return fmt.Errorf("resolve provider: %w", rErr) // infrastructure: let the queue retry
		}
	}

	// 4. Attempt record (limit enforced per retry cycle).
	attempt := &domain.NotificationDeliveryAttempt{Status: "PROCESSING", ProviderType: string(ref.Type),
		ProviderConfigID: ref.ConfigID, ProviderConfigVersion: ref.ConfigVersion}
	attemptNumber, err := uc.repo.CreateDeliveryAttempt(ctx, task.ProjectID, delivery.ID, token, attempt)
	if errors.Is(err, domain.ErrMaxRetriesExceeded) {
		if err := uc.repo.MarkDeliveryDeadLettered(ctx, task.ProjectID, delivery.ID, token, "maximum delivery attempts exceeded"); err != nil {
			return fmt.Errorf("dead-letter exhausted delivery: %w", err)
		}
		lg.Error("delivery.dead_lettered", "reason", "attempts exhausted before send")
		return nil
	}
	if err != nil {
		return fmt.Errorf("create attempt: %w", err)
	}
	lg = lg.With(notiflog.KeyAttempt, attemptNumber, "cycle_attempt", attempt.CycleAttemptNumber,
		"provider_type", ref.Type, "provider_config_version", ref.ConfigVersion)

	// 5. Send under heartbeat.
	var providerID string
	sendErr := rErr
	if sendErr == nil {
		sendCtx, stop := uc.startHeartbeat(ctx, task.ProjectID, delivery.ID, token, task.RetryCycle)
		sendStart := time.Now()
		providerID, sendErr = send(sendCtx)
		if stop() {
			lg.Error("delivery.ownership_lost", "send_succeeded", sendErr == nil)
			return fmt.Errorf("delivery processing ownership lost: %s", delivery.ID)
		}
		lg.Info("provider.send_finished", notiflog.Since(sendStart), "ok", sendErr == nil)
	}

	if sendErr == nil {
		return uc.accept(ctx, lg, task.ProjectID, delivery.ID, attemptNumber, token, providerID, start)
	}
	return uc.fail(ctx, lg, task.ProjectID, delivery, attempt, attemptNumber, token, sendErr, start)
}

func (uc *ProcessDeliveryUseCase) accept(ctx context.Context, lg *slog.Logger, projectID, deliveryID string, attemptNumber int, token, providerID string, start time.Time) error {
	if err := uc.repo.FinishAttempt(ctx, projectID, deliveryID, attemptNumber, token, "ACCEPTED", providerID, "", ""); err != nil {
		return fmt.Errorf("finish attempt: %w", err)
	}
	if providerID != "" {
		if err := uc.repo.UpdateDeliveryProviderID(ctx, projectID, deliveryID, token, providerID); err != nil {
			return fmt.Errorf("save provider id: %w", err)
		}
	}
	if err := uc.repo.UpdateDeliveryStatus(ctx, projectID, deliveryID, token, domain.DeliveryAccepted); err != nil {
		return fmt.Errorf("mark accepted: %w", err)
	}
	lg.Info("delivery.accepted", "provider_message_id", providerID, notiflog.Since(start))
	return nil
}

func (uc *ProcessDeliveryUseCase) fail(ctx context.Context, lg *slog.Logger, projectID string, d *domain.NotificationDelivery,
	attempt *domain.NotificationDeliveryAttempt, attemptNumber int, token string, sendErr error, start time.Time) error {

	code := ""
	if pe, ok := domain.IsProviderError(sendErr); ok {
		code = pe.Code
	}
	if err := uc.repo.FinishAttempt(ctx, projectID, d.ID, attemptNumber, token, "FAILED", "", code, sendErr.Error()); err != nil {
		return fmt.Errorf("finish failed attempt: %w", err)
	}

	decision := ClassifyProviderError(sendErr)
	lg = lg.With("decision", decision, "error_code", code, notiflog.Err(sendErr))

	switch decision {
	case FailureRetry:
		if attempt.CycleAttemptNumber >= uc.policy.MaxAttemptsPerCycle {
			if err := uc.repo.MarkDeliveryDeadLettered(ctx, projectID, d.ID, token, sendErr.Error()); err != nil {
				return fmt.Errorf("dead-letter delivery: %w", err)
			}
			lg.Error("delivery.dead_lettered", "max_attempts", uc.policy.MaxAttemptsPerCycle, notiflog.Since(start))
			return nil
		}
		delay := calculateProviderRetryDelay(attempt.CycleAttemptNumber, sendErr, uc.policy.BaseRetryDelay, uc.policy.MaxRetryDelay)
		next := time.Now().Add(delay)
		if err := uc.repo.UpdateDeliveryRetry(ctx, projectID, d.ID, token, domain.DeliveryRetrying, next, sendErr.Error()); err != nil {
			return fmt.Errorf("schedule retry: %w", err)
		}
		lg.Warn("delivery.retry_scheduled", notiflog.KeyRetryIn, delay.String(), notiflog.KeyNextRetryAt, next.UTC())
		return nil

	case FailurePermanent:
		if d.Channel == domain.ChannelPush && code == "FCM_UNREGISTERED" && uc.devices != nil {
			if err := uc.devices.DeactivateDeviceByToken(ctx, projectID, d.Recipient); err != nil {
				return fmt.Errorf("deactivate unregistered device: %w", err)
			}
			lg.Info("device.deactivated_unregistered_token")
		}
		if err := uc.repo.UpdateDeliveryRetry(ctx, projectID, d.ID, token, domain.DeliveryFailed, time.Time{}, sendErr.Error()); err != nil {
			return fmt.Errorf("mark failed: %w", err)
		}
		lg.Error("delivery.failed_permanently", notiflog.Since(start))
		return nil

	default: // ambiguous: provider may have accepted; never resend blindly
		if err := uc.repo.UpdateDeliveryStatus(ctx, projectID, d.ID, token, domain.DeliveryUnknown); err != nil {
			return fmt.Errorf("mark unknown: %w", err)
		}
		lg.Warn("delivery.outcome_unknown", notiflog.Since(start))
		return nil
	}
}

// startHeartbeat renews the lease every HeartbeatInterval. If ownership is
// lost (or the DB is unreachable) the send context is cancelled. stop()
// returns true when ownership was lost.
func (uc *ProcessDeliveryUseCase) startHeartbeat(ctx context.Context, projectID, deliveryID, token string, cycle int) (context.Context, func() bool) {
	hbCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	lost := false

	go func() {
		defer close(done)
		t := time.NewTicker(uc.policy.HeartbeatInterval)
		defer t.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-t.C:
				c, cc := context.WithTimeout(hbCtx, 10*time.Second)
				owned, err := uc.repo.HeartbeatDelivery(c, projectID, deliveryID, token, cycle)
				cc()
				if err != nil || !owned {
					if hbCtx.Err() != nil {
						return
					}
					notiflog.From(ctx).Warn("delivery.heartbeat_lost", notiflog.Err(err))
					lost = true
					cancel()
					return
				}
			}
		}
	}()

	return hbCtx, func() bool {
		cancel()
		<-done
		return lost
	}
}

// pushData converts notification data to FCM's string map.
func pushData(n *domain.Notification) map[string]string {
	if len(n.Metadata) == 0 {
		return nil
	}
	out := make(map[string]string, len(n.Metadata)+1)
	for k, v := range n.Metadata {
		if s, ok := v.(string); ok {
			out[k] = s
			continue
		}
		b, _ := json.Marshal(v)
		out[k] = string(b)
	}
	out["notification_id"] = n.ID
	return out
}
