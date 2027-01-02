// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	notificationKindAttendance          = "attendance"
	notificationKindAttendanceRedaction = "attendance_redaction"
	notificationKindUpcoming24h         = "upcoming_24h"
	notificationKindUpcoming1h          = "upcoming_1h"
	notificationKindWeeklyDigest        = "weekly_digest"

	notificationRouteCampaign = "campaign"
	notificationRouteGlobal   = "global"
)

// notificationIntent durable notification record. Reasons,
// notes other private attendance text intentionally absent.
type notificationIntent struct {
	IdempotencyID string `json:"idempotencyId"`
	CampaignID    string `json:"campaignId"`
	Kind          string `json:"kind"`
	RouteScope    string `json:"routeScope"`
	GuildID       string `json:"guildId"`
	ChannelID     string `json:"channelId"`
	GMID          string `json:"gmId"`
	SlotID        string `json:"slotId"`
	CastMemberID  string `json:"castMemberId"`
	Status        string `json:"status"`
}

func normalizeNotificationValue(value string) string {
	return strings.TrimSpace(value)
}

func notificationIdempotencyID(kind string, parts ...string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(strconv.Itoa(len(kind)) + ":" + kind))
	for _, part := range parts {
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(strconv.Itoa(len(part)) + ":" + part))
	}
	return kind + ":" + hex.EncodeToString(h.Sum(nil))[:32]
}

func attendanceNotificationKinds(prior *attendanceRow, next attendanceRow) []string {
	priorStatus := "in"
	if prior != nil && prior.status != "" {
		priorStatus = prior.status
	}
	kinds := make([]string, 0, 2)
	if priorStatus != next.status {
		kinds = append(kinds, notificationKindAttendance)
	}
	if prior != nil && prior.sharedReason.Valid && !next.sharedReason.Valid {
		kinds = append(kinds, notificationKindAttendanceRedaction)
	}
	return kinds
}

func buildAttendanceNotificationIntents(campaign scheduleCampaign, settings scheduleSettings, slot CalendarSlot, member scheduleCastMember, prior *attendanceRow, next attendanceRow, revision int64) []notificationIntent {
	kinds := attendanceNotificationKinds(prior, next)
	guildID := normalizeNotificationValue(settings.GuildID)
	channelID := normalizeNotificationValue(settings.SchedulingChannelID)
	if len(kinds) == 0 || guildID == "" || channelID == "" {
		return nil
	}
	gmID := normalizeNotificationValue(campaign.GMID)
	out := make([]notificationIntent, 0, len(kinds))
	for _, kind := range kinds {
		out = append(out, notificationIntent{
			IdempotencyID: notificationIdempotencyID(
				kind,
				campaign.ID,
				slot.ID,
				member.ID,
				next.status,
				strconv.FormatInt(revision, 10),
			),
			CampaignID:   campaign.ID,
			Kind:         kind,
			RouteScope:   notificationRouteCampaign,
			GuildID:      guildID,
			ChannelID:    channelID,
			GMID:         gmID,
			SlotID:       slot.ID,
			CastMemberID: member.ID,
			Status:       next.status,
		})
	}
	return out
}

func enqueueAttendanceNotification(ctx context.Context, tx *sql.Tx, campaign scheduleCampaign, slot CalendarSlot, member scheduleCastMember, prior *attendanceRow, next attendanceRow, revision int64) error {
	if len(attendanceNotificationKinds(prior, next)) == 0 {
		return nil
	}
	settings, err := loadScheduleSettings(ctx, tx, campaign.ID)
	if err != nil {
		return err
	}
	for _, intent := range buildAttendanceNotificationIntents(campaign, settings, slot, member, prior, next, revision) {
		if _, err := tx.ExecContext(ctx, `
			insert into notification_intent (
				idempotency_id, campaign_id, kind, route_scope,
				guild_id, channel_id, gm_id, slot_id, cast_member_id, status
			) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			on conflict (idempotency_id) do nothing`,
			intent.IdempotencyID, intent.CampaignID, intent.Kind, intent.RouteScope,
			intent.GuildID, intent.ChannelID, intent.GMID,
			intent.SlotID, intent.CastMemberID, intent.Status,
		); err != nil {
			return err
		}
		if err := enqueueNotificationJob(ctx, tx, notificationJob{
			IdempotencyID:    intent.IdempotencyID,
			CampaignID:       intent.CampaignID,
			Kind:             intent.Kind,
			RouteScope:       intent.RouteScope,
			GuildID:          intent.GuildID,
			ChannelID:        intent.ChannelID,
			GMID:             intent.GMID,
			SlotID:           intent.SlotID,
			CastMemberID:     intent.CastMemberID,
			AttendanceStatus: intent.Status,
		}, nil); err != nil {
			return err
		}
	}
	return nil
}

type notificationPlanCampaign struct {
	ID                  string
	Name                string
	ShortName           string
	Status              string
	GMID                string
	GuildID             string
	SchedulingChannelID string
	DigestGuildID       string
	DigestChannelID     string
	DigestTimezone      string
	DigestHour          int
	Slots               []CalendarSlot
}

type notificationRoute struct {
	GuildID        string
	ChannelID      string
	Timezone       string
	Zone           string
	Hour           int
	DigestHour     int
	DigestTimezone string
}

type notificationPlanInput struct {
	Campaigns    []notificationPlanCampaign
	GlobalRoutes []notificationRoute
}

type upcomingNotification struct {
	IdempotencyID string    `json:"idempotencyId"`
	Kind          string    `json:"kind"`
	RouteScope    string    `json:"routeScope"`
	CampaignID    string    `json:"campaignId"`
	CampaignName  string    `json:"campaignName,omitempty"`
	SlotID        string    `json:"slotId"`
	GuildID       string    `json:"guildId"`
	ChannelID     string    `json:"channelId"`
	GMID          string    `json:"gmId"`
	Date          string    `json:"date"`
	Start         time.Time `json:"start"`
	Number        *int      `json:"number,omitempty"`
}

type digestSlot struct {
	SlotID       string    `json:"slotId"`
	CampaignName string    `json:"campaignName,omitempty"`
	Date         string    `json:"date"`
	Start        time.Time `json:"start"`
	Number       *int      `json:"number,omitempty"`
}

type weeklyDigestNotification struct {
	IdempotencyID string       `json:"idempotencyId"`
	Kind          string       `json:"kind"`
	RouteScope    string       `json:"routeScope"`
	CampaignID    string       `json:"campaignId"`
	GuildID       string       `json:"guildId"`
	ChannelID     string       `json:"channelId"`
	GMID          string       `json:"gmId"`
	Timezone      string       `json:"timezone"`
	WindowStart   string       `json:"windowStart"`
	WindowEnd     string       `json:"windowEnd"`
	Sets          []digestSlot `json:"sets"`
	Skips         []digestSlot `json:"skips"`
}

type notificationPlan struct {
	Upcoming []upcomingNotification     `json:"upcoming"`
	Digests  []weeklyDigestNotification `json:"digests"`
}

func upcomingNotificationID(n upcomingNotification) string {
	return notificationIdempotencyID(
		n.Kind,
		n.CampaignID,
		n.SlotID,
		n.Start.UTC().Format(time.RFC3339Nano),
		n.RouteScope,
		n.GuildID,
		n.ChannelID,
	)
}

func weeklyDigestNotificationID(route notificationRoute, windowStart, windowEnd time.Time) string {
	return notificationIdempotencyID(
		notificationKindWeeklyDigest,
		route.GuildID,
		route.ChannelID,
		route.Timezone,
		strconv.Itoa(route.Hour),
		windowStart.Format(time.RFC3339Nano),
		windowEnd.Format(time.RFC3339Nano),
	)
}

type scopedNotificationRoute struct {
	scope string
	route notificationRoute
}

func notificationRouteTimezone(route notificationRoute) string {
	for _, value := range []string{route.Timezone, route.Zone, route.DigestTimezone} {
		if value = normalizeNotificationValue(value); value != "" {
			return value
		}
	}
	return "UTC"
}

func notificationRouteHour(route notificationRoute) int {
	if route.Hour != 0 {
		return route.Hour
	}
	if route.DigestHour != 0 {
		return route.DigestHour
	}
	return 0
}

func normalizeNotificationRoute(route notificationRoute) (notificationRoute, bool) {
	route.GuildID = normalizeNotificationValue(route.GuildID)
	route.ChannelID = normalizeNotificationValue(route.ChannelID)
	if route.GuildID == "" || route.ChannelID == "" {
		return notificationRoute{}, false
	}
	route.Timezone = notificationRouteTimezone(route)
	route.Hour = notificationRouteHour(route)
	route.Zone = ""
	route.DigestTimezone = ""
	route.DigestHour = 0
	return route, true
}

func planScopedRoutes(campaignRoute notificationRoute, globalRoutes []notificationRoute) []scopedNotificationRoute {
	out := make([]scopedNotificationRoute, 0, 1+len(globalRoutes))
	campaign, campaignOK := normalizeNotificationRoute(campaignRoute)
	if !campaignOK {
		return out
	}
	seen := make(map[string]struct{}, 1+len(globalRoutes))
	add := func(scope string, route notificationRoute) {
		key := route.GuildID + "\x00" + route.ChannelID
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		out = append(out, scopedNotificationRoute{scope: scope, route: route})
	}
	add(notificationRouteCampaign, campaign)
	for _, raw := range globalRoutes {
		route, ok := normalizeNotificationRoute(raw)
		if !ok || route.GuildID != campaign.GuildID || route.ChannelID == campaign.ChannelID {
			continue
		}
		add(notificationRouteGlobal, route)
	}
	return out
}

func notificationKindsDue(start, now time.Time) []string {
	kinds := make([]string, 0, 2)
	due24h := start.Add(-24 * time.Hour)
	if !now.Before(due24h) && now.Before(due24h.Add(2*time.Hour)) {
		kinds = append(kinds, notificationKindUpcoming24h)
	}
	due1h := start.Add(-time.Hour)
	if !now.Before(due1h) && now.Before(due1h.Add(15*time.Minute)) {
		kinds = append(kinds, notificationKindUpcoming1h)
	}
	return kinds
}

func configuredDigestRoutes(globalRoutes []notificationRoute) ([]notificationRoute, error) {
	seen := make(map[string]struct{}, len(globalRoutes))
	out := make([]notificationRoute, 0, len(globalRoutes))
	for _, raw := range globalRoutes {
		route, ok := normalizeNotificationRoute(raw)
		if !ok {
			continue
		}
		key := route.GuildID + "\x00" + route.ChannelID
		if _, exists := seen[key]; exists {
			continue
		}
		if route.Hour < 0 || route.Hour > 23 {
			return nil, fmt.Errorf("ledger: invalid digest hour %d", route.Hour)
		}
		if _, err := time.LoadLocation(route.Timezone); err != nil {
			return nil, fmt.Errorf("ledger: invalid digest timezone %q: %w", route.Timezone, err)
		}
		seen[key] = struct{}{}
		out = append(out, route)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].GuildID != out[j].GuildID {
			return out[i].GuildID < out[j].GuildID
		}
		return out[i].ChannelID < out[j].ChannelID
	})
	return out, nil
}

func configuredDigestGuilds(routes []notificationRoute, campaigns []notificationPlanCampaign) []notificationRoute {
	byGuild := make(map[string][]notificationRoute, len(routes))
	guildIDs := make([]string, 0, len(routes))
	for _, route := range routes {
		if _, exists := byGuild[route.GuildID]; !exists {
			guildIDs = append(guildIDs, route.GuildID)
		}
		byGuild[route.GuildID] = append(byGuild[route.GuildID], route)
	}
	sort.Strings(guildIDs)
	out := make([]notificationRoute, 0, len(guildIDs))
	for _, guildID := range guildIDs {
		candidates := byGuild[guildID]
		chosen := candidates[0]
		foundValid := false
		for _, candidate := range candidates {
			for _, campaign := range campaigns {
				if campaign.Status != "active" || normalizeNotificationValue(campaign.GuildID) != guildID {
					continue
				}
				if normalizeNotificationValue(campaign.SchedulingChannelID) != candidate.ChannelID {
					chosen = candidate
					foundValid = true
					break
				}
			}
			if foundValid {
				break
			}
		}
		out = append(out, chosen)
	}
	return out
}

func weeklyDigestWindow(now time.Time, loc *time.Location, hour int) (time.Time, time.Time) {
	local := now.In(loc)
	daysSinceMonday := (int(local.Weekday()) + 6) % 7
	year, month, day := local.Date()
	monday := time.Date(year, month, day-daysSinceMonday, 12, 0, 0, 0, loc)
	start := instantInLocation(monday.Year(), monday.Month(), monday.Day(), hour, 0, loc)
	if start.After(now) {
		monday = monday.AddDate(0, 0, -7)
		start = instantInLocation(monday.Year(), monday.Month(), monday.Day(), hour, 0, loc)
	}
	next := monday.AddDate(0, 0, 7)
	end := instantInLocation(next.Year(), next.Month(), next.Day(), hour, 0, loc)
	return start, end
}

// PlanNotifications is a pure clock-driven plan. Upcoming reminders are split
// between campaign and same-guild global routes. Weekly digests run once per
// configured guild for the latest Monday local-hour window with a 2h catchup.
func PlanNotifications(now time.Time, input notificationPlanInput) (notificationPlan, error) {
	now = now.UTC()
	plan := notificationPlan{
		Upcoming: make([]upcomingNotification, 0),
		Digests:  make([]weeklyDigestNotification, 0),
	}
	globalRoutes := append([]notificationRoute(nil), input.GlobalRoutes...)
	campaigns := append([]notificationPlanCampaign(nil), input.Campaigns...)
	sort.SliceStable(campaigns, func(i, j int) bool { return campaigns[i].ID < campaigns[j].ID })

	for _, campaign := range campaigns {
		if campaign.Status != "active" {
			continue
		}
		gmID := normalizeNotificationValue(campaign.GMID)
		campaignName := normalizeNotificationValue(campaign.Name)
		if campaignName == "" {
			campaignName = normalizeNotificationValue(campaign.ShortName)
		}
		slots := append([]CalendarSlot(nil), campaign.Slots...)
		sort.SliceStable(slots, func(i, j int) bool {
			if !slots[i].Start.Equal(slots[j].Start) {
				return slots[i].Start.Before(slots[j].Start)
			}
			return slots[i].ID < slots[j].ID
		})

		upcomingRoutes := planScopedRoutes(notificationRoute{
			GuildID:   campaign.GuildID,
			ChannelID: campaign.SchedulingChannelID,
		}, globalRoutes)
		for _, slot := range slots {
			if slot.Cancelled || slot.Skipped || !slot.Start.After(now) {
				continue
			}
			start := slot.Start.UTC()
			for _, kind := range notificationKindsDue(start, now) {
				for _, route := range upcomingRoutes {
					entry := upcomingNotification{
						Kind:         kind,
						RouteScope:   route.scope,
						CampaignID:   campaign.ID,
						CampaignName: campaignName,
						SlotID:       slot.ID,
						GuildID:      route.route.GuildID,
						ChannelID:    route.route.ChannelID,
						GMID:         gmID,
						Date:         slot.Date,
						Start:        start,
						Number:       slot.Number,
					}
					entry.IdempotencyID = upcomingNotificationID(entry)
					plan.Upcoming = append(plan.Upcoming, entry)
				}
			}
		}
	}

	digestRoutes, err := configuredDigestRoutes(globalRoutes)
	if err != nil {
		return notificationPlan{}, err
	}
	digestRoutes = configuredDigestGuilds(digestRoutes, campaigns)
	for _, route := range digestRoutes {
		loc, err := time.LoadLocation(route.Timezone)
		if err != nil {
			return notificationPlan{}, fmt.Errorf("ledger: invalid digest timezone %q: %w", route.Timezone, err)
		}
		windowStart, windowEnd := weeklyDigestWindow(now, loc, route.Hour)
		if now.Before(windowStart) || !now.Before(windowStart.Add(2*time.Hour)) {
			continue
		}
		sets := make([]digestSlot, 0)
		campaignIDs := make([]string, 0)
		gmID := ""
		for _, campaign := range campaigns {
			if campaign.Status != "active" {
				continue
			}
			if normalizeNotificationValue(campaign.GuildID) != route.GuildID {
				continue
			}
			if normalizeNotificationValue(campaign.SchedulingChannelID) == route.ChannelID {
				continue
			}
			campaignName := normalizeNotificationValue(campaign.Name)
			if campaignName == "" {
				campaignName = normalizeNotificationValue(campaign.ShortName)
			}
			slots := append([]CalendarSlot(nil), campaign.Slots...)
			sort.SliceStable(slots, func(i, j int) bool {
				if !slots[i].Start.Equal(slots[j].Start) {
					return slots[i].Start.Before(slots[j].Start)
				}
				return slots[i].ID < slots[j].ID
			})
			added := false
			for _, slot := range slots {
				if slot.Cancelled || slot.Skipped {
					continue
				}
				start := slot.Start.UTC()
				if start.Before(windowStart) || !start.Before(windowEnd) {
					continue
				}
				sets = append(sets, digestSlot{
					SlotID:       slot.ID,
					CampaignName: campaignName,
					Date:         slot.Date,
					Start:        start,
					Number:       slot.Number,
				})
				added = true
			}
			if added {
				campaignIDs = append(campaignIDs, campaign.ID)
				if gmID == "" {
					gmID = normalizeNotificationValue(campaign.GMID)
				}
			}
		}
		if len(sets) == 0 {
			continue
		}
		sort.SliceStable(sets, func(i, j int) bool {
			if !sets[i].Start.Equal(sets[j].Start) {
				return sets[i].Start.Before(sets[j].Start)
			}
			if sets[i].SlotID != sets[j].SlotID {
				return sets[i].SlotID < sets[j].SlotID
			}
			return sets[i].Date < sets[j].Date
		})
		campaignID := ""
		if len(campaignIDs) == 1 {
			campaignID = campaignIDs[0]
		}
		skips := make([]digestSlot, 0)
		plan.Digests = append(plan.Digests, weeklyDigestNotification{
			IdempotencyID: weeklyDigestNotificationID(route, windowStart, windowEnd),
			Kind:          notificationKindWeeklyDigest,
			RouteScope:    notificationRouteGlobal,
			CampaignID:    campaignID,
			GuildID:       route.GuildID,
			ChannelID:     route.ChannelID,
			GMID:          gmID,
			Timezone:      route.Timezone,
			WindowStart:   windowStart.In(loc).Format(dateLayout),
			WindowEnd:     windowEnd.In(loc).Format(dateLayout),
			Sets:          append([]digestSlot(nil), sets...),
			Skips:         skips,
		})
	}

	sort.SliceStable(plan.Upcoming, func(i, j int) bool {
		if !plan.Upcoming[i].Start.Equal(plan.Upcoming[j].Start) {
			return plan.Upcoming[i].Start.Before(plan.Upcoming[j].Start)
		}
		if plan.Upcoming[i].CampaignID != plan.Upcoming[j].CampaignID {
			return plan.Upcoming[i].CampaignID < plan.Upcoming[j].CampaignID
		}
		if plan.Upcoming[i].SlotID != plan.Upcoming[j].SlotID {
			return plan.Upcoming[i].SlotID < plan.Upcoming[j].SlotID
		}
		if plan.Upcoming[i].Kind != plan.Upcoming[j].Kind {
			return plan.Upcoming[i].Kind < plan.Upcoming[j].Kind
		}
		if plan.Upcoming[i].RouteScope != plan.Upcoming[j].RouteScope {
			return plan.Upcoming[i].RouteScope < plan.Upcoming[j].RouteScope
		}
		if plan.Upcoming[i].GuildID != plan.Upcoming[j].GuildID {
			return plan.Upcoming[i].GuildID < plan.Upcoming[j].GuildID
		}
		return plan.Upcoming[i].ChannelID < plan.Upcoming[j].ChannelID
	})
	sort.SliceStable(plan.Digests, func(i, j int) bool {
		if plan.Digests[i].CampaignID != plan.Digests[j].CampaignID {
			return plan.Digests[i].CampaignID < plan.Digests[j].CampaignID
		}
		if plan.Digests[i].RouteScope != plan.Digests[j].RouteScope {
			return plan.Digests[i].RouteScope < plan.Digests[j].RouteScope
		}
		if plan.Digests[i].GuildID != plan.Digests[j].GuildID {
			return plan.Digests[i].GuildID < plan.Digests[j].GuildID
		}
		if plan.Digests[i].ChannelID != plan.Digests[j].ChannelID {
			return plan.Digests[i].ChannelID < plan.Digests[j].ChannelID
		}
		return plan.Digests[i].WindowStart < plan.Digests[j].WindowStart
	})
	return plan, nil
}
