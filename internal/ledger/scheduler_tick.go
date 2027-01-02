// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// RunSchedulerTick reconciles active and paused campaign calendars.
func (a App) RunSchedulerTick(ctx context.Context, now time.Time) error {
	if a.Store == nil || a.Store.DB == nil {
		return errors.New("scheduler tick: store is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	listCtx, cancelList := context.WithTimeout(ctx, operationTimeout)
	rows, err := a.Store.DB.QueryContext(listCtx, `
		select id
		from campaign
		where status in ('active', 'paused')
		order by id`)
	if err != nil {
		cancelList()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("list campaigns: %w", err)
	}
	campaignIDs := make([]string, 0)
	for rows.Next() {
		var campaignID string
		if err := rows.Scan(&campaignID); err != nil {
			_ = rows.Close()
			cancelList()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("list campaigns: %w", err)
		}
		campaignIDs = append(campaignIDs, campaignID)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		cancelList()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("list campaigns: %w", err)
	}
	_ = rows.Close()
	cancelList()

	var errs []error
	for _, campaignID := range campaignIDs {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(errs, err)...)
		}
		if err := a.reconcileSchedulerCampaign(ctx, campaignID, now); err != nil {
			errs = append(errs, fmt.Errorf("reconcile campaign %s: %w", campaignID, err))
			if ctx.Err() != nil {
				return errors.Join(append(errs, ctx.Err())...)
			}
		}
	}
	return errors.Join(errs...)
}

// MaterializeSchedulerNotifications materializes the synthetic notification
// plan without dispatching it.
func (a App) MaterializeSchedulerNotifications(ctx context.Context, now time.Time) error {
	if a.Store == nil || a.Store.DB == nil {
		return errors.New("scheduler tick: store is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	return a.materializeSchedulerNotifications(ctx, now)
}

// RunSchedulerNotificationTick materializes due notifications and dispatches
// pending deliveries when a sender is configured.
func (a App) RunSchedulerNotificationTick(ctx context.Context, now time.Time) error {
	if err := a.MaterializeSchedulerNotifications(ctx, now); err != nil {
		return err
	}
	if a.Notify == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	_, err := a.dispatchNotificationBatch(ctx, now)
	return err
}

func (a App) reconcileSchedulerCampaign(ctx context.Context, campaignID string, now time.Time) error {
	txCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(txCtx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var status string
	var startNumber int
	err = tx.QueryRowContext(txCtx, `
		select status, start_number
		from campaign
		where id = $1
		for update`, campaignID).Scan(&status, &startNumber)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if status != "active" && status != "paused" {
		return nil
	}
	if err := reconcileCalendar(txCtx, tx, campaignID, startNumber, now, false); err != nil {
		return err
	}
	return tx.Commit()
}

func (a App) materializeSchedulerNotifications(ctx context.Context, now time.Time) error {
	txCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(txCtx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := persistNotificationPlan(txCtx, tx, now); err != nil {
		return err
	}
	return tx.Commit()
}
