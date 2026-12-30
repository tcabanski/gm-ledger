// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"net/http"
	"sort"
	"strconv"
	"time"
)

const legacyWriteDisabled = "legacy_write_disabled"

type legacyCampaignView struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

type legacyScheduleRouting struct {
	GuildID             string `json:"guildId"`
	SchedulingChannelID string `json:"schedulingChannelId"`
}

type legacyScheduleRoute struct {
	ID          string                `json:"id"`
	Name        string                `json:"name"`
	TitlePrefix string                `json:"titlePrefix"`
	ShortName   string                `json:"shortName"`
	System      string                `json:"system"`
	Status      string                `json:"status"`
	Routing     legacyScheduleRouting `json:"routing"`
}

type legacyCampaignSchedule struct {
	legacyScheduleRoute
	Sessions []legacyCampaignSession `json:"sessions"`
}

type legacyCampaignSession struct {
	ID       string    `json:"id"`
	Number   *int      `json:"number"`
	StartsAt time.Time `json:"startsAt"`
	Duration int       `json:"duration"`
	Title    *string   `json:"title"`
	Teaser   *string   `json:"teaser"`
}

type legacySettings struct {
	Mode                string `json:"mode"`
	UpdateNextTitle     bool   `json:"updateNextTitle"`
	UpdateNextTeaser    bool   `json:"updateNextTeaser"`
	FoundryPosting      bool   `json:"foundryPosting"`
	PrepDelivery        bool   `json:"prepDelivery"`
	NotesDelivery       bool   `json:"notesDelivery"`
	TitlePrefix         string `json:"titlePrefix"`
	FixedTeaser         string `json:"fixedTeaser"`
	ObsidianFolder      string `json:"obsidianFolder"`
	FoundryWorld        string `json:"foundryWorld"`
	GuildID             string `json:"guildId"`
	SchedulingChannelID string `json:"schedulingChannelId"`
	NotesChannelID      string `json:"notesChannelId"`
	RecordingChannelID  string `json:"recordingChannelId"`
}

type legacyRule struct {
	CampaignID string `json:"campaignId"`
	Effective  string `json:"effective"`
	FirstDate  string `json:"firstDate"`
	LocalTime  string `json:"localTime"`
	Timezone   string `json:"timezone"`
	HonorsDST  bool   `json:"honorsDst"`
	Duration   int    `json:"duration"`
	Pattern    string `json:"pattern"`
	Ordinal    *int   `json:"ordinal"`
}

type legacyCastCompanion = scheduleCastCompanion

type legacyCastMember struct {
	CampaignID    string                `json:"campaignId"`
	ID            string                `json:"id"`
	CharacterName string                `json:"characterName"`
	DiscordName   *string               `json:"discordName"`
	DiscordID     *string               `json:"discordId"`
	RealName      *string               `json:"realName"`
	Retired       bool                  `json:"retired"`
	IsGM          bool                  `json:"isGm"`
	Companions    []legacyCastCompanion `json:"companions"`
}

type legacyWorkflowView struct {
	ID          string                `json:"id"`
	Name        string                `json:"name"`
	TitlePrefix string                `json:"titlePrefix"`
	ShortName   string                `json:"shortName"`
	System      string                `json:"system"`
	Status      string                `json:"status"`
	Description string                `json:"description"`
	StartNumber int                   `json:"startNumber"`
	Routing     legacyScheduleRouting `json:"routing"`
	Settings    legacySettings        `json:"settings"`
	Rules       []legacyRule          `json:"rules"`
	Cast        []legacyCastMember    `json:"cast"`
}

type legacyPendingProcessing struct {
	Status           string  `json:"status"`
	Attempts         int     `json:"attempts"`
	ProcessUpdatedAt *string `json:"processUpdatedAt"`
	Reason           *string `json:"reason"`
	LastError        *string `json:"lastError"`
	RetryRequestedAt *string `json:"retryRequestedAt"`
	RetryClaimedAt   *string `json:"retryClaimedAt"`
}

type legacySessionContent struct {
	CampaignID   string `json:"campaignId"`
	Number       int    `json:"number"`
	Title        string `json:"title"`
	Teaser       string `json:"teaser"`
	TitleManual  bool   `json:"titleManual"`
	TeaserManual bool   `json:"teaserManual"`
}

type legacySession struct {
	ID          string                  `json:"id"`
	Date        string                  `json:"date"`
	StartsAt    time.Time               `json:"startsAt"`
	Duration    int                     `json:"duration"`
	Skipped     bool                    `json:"skipped"`
	Extra       bool                    `json:"extra"`
	SessionZero bool                    `json:"sessionZero"`
	Number      *int                    `json:"number"`
	Content     *legacySessionContent   `json:"content"`
	Processing  legacyPendingProcessing `json:"processing"`
}

func legacyRouteFor(c scheduleCampaign, settings scheduleSettings) legacyScheduleRoute {
	return legacyScheduleRoute{
		ID:          c.ID,
		Name:        c.Name,
		TitlePrefix: settings.TitlePrefix,
		ShortName:   c.ShortName,
		System:      c.System,
		Status:      c.Status,
		Routing: legacyScheduleRouting{
			GuildID:             settings.GuildID,
			SchedulingChannelID: settings.SchedulingChannelID,
		},
	}
}

func legacySettingsFor(settings scheduleSettings) legacySettings {
	return legacySettings{
		Mode:                settings.Mode,
		UpdateNextTitle:     settings.UpdateNextTitle,
		UpdateNextTeaser:    settings.UpdateNextTeaser,
		FoundryPosting:      settings.FoundryPosting,
		PrepDelivery:        settings.PrepDelivery,
		NotesDelivery:       settings.NotesDelivery,
		TitlePrefix:         settings.TitlePrefix,
		FixedTeaser:         settings.FixedTeaser,
		ObsidianFolder:      settings.DocumentFolder,
		FoundryWorld:        settings.FoundryWorld,
		GuildID:             settings.GuildID,
		SchedulingChannelID: settings.SchedulingChannelID,
		NotesChannelID:      settings.NotesChannelID,
		RecordingChannelID:  settings.RecordingChannelID,
	}
}

func (a App) mountScheduleLegacy(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/schedule", a.legacySchedule)
	mux.HandleFunc("GET /api/v1/campaigns", a.legacyCampaigns)
	mux.HandleFunc("GET /api/v1/campaigns/{id}/schedule", a.legacyCampaignSchedule)
	mux.HandleFunc("GET /api/v1/campaigns/{id}/workflow", a.legacyWorkflow)
	mux.HandleFunc("GET /api/v1/campaigns/{id}/sessions", a.legacySessions)

	disabled := func(scope string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !a.requireLegacyScope(w, r, scope) {
				return
			}
			fail(w, http.StatusGone, legacyWriteDisabled)
		}
	}
	mux.HandleFunc("POST /api/v1/campaigns/{id}/sessions/{slot}/processing/start", disabled("processing:write"))
	mux.HandleFunc("PUT /api/v1/campaigns/{id}/sessions/{slot}/processing/result", disabled("processing:write"))
	mux.HandleFunc("PUT /api/v1/campaigns/{id}/sessions/{slot}/processing/progress", disabled("processing:write"))
	mux.HandleFunc("POST /api/v1/campaigns/{id}/sessions/{slot}/notes", disabled("notes:write"))
	mux.HandleFunc("GET /api/v1/campaigns/{id}/sessions/{slot}/notes", disabled("notes:write"))
	mux.HandleFunc("POST /api/v1/processing/retries/claim", disabled("processing:write"))
	mux.HandleFunc("PATCH /api/v1/campaigns/{id}/next-content", disabled("content:write"))
}

func (a App) legacyRead(w http.ResponseWriter, r *http.Request, scope string, fn func(context.Context, *sql.Tx) (any, error)) {
	if !a.requireLegacyScope(w, r, scope) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()
	out, err := fn(ctx, tx)
	if err != nil {
		failSchedule(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, out)
}

func (a App) legacySchedule(w http.ResponseWriter, r *http.Request) {
	a.legacyRead(w, r, "schedule:read", func(ctx context.Context, tx *sql.Tx) (any, error) {
		rows, err := tx.QueryContext(ctx, `
			select `+scheduleCampaignColumns+`
			from campaign
			where status = 'active'
			order by lower(name), id`)
		if err != nil {
			return nil, err
		}
		active := make([]scheduleCampaign, 0)
		for rows.Next() {
			c, err := scanScheduleCampaign(rows)
			if err != nil {
				_ = rows.Close()
				return nil, err
			}
			active = append(active, c)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
		out := make([]legacyScheduleRoute, 0, len(active))
		for _, c := range active {
			settings, err := loadScheduleSettings(ctx, tx, c.ID)
			if err != nil {
				return nil, err
			}
			out = append(out, legacyRouteFor(c, settings))
		}
		return out, nil
	})
}

func (a App) legacyCampaigns(w http.ResponseWriter, r *http.Request) {
	a.legacyRead(w, r, "workflow:read", func(ctx context.Context, tx *sql.Tx) (any, error) {
		rows, err := tx.QueryContext(ctx, `
			select id, name, status
			from campaign
			order by lower(name), id`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := make([]legacyCampaignView, 0)
		for rows.Next() {
			var c legacyCampaignView
			if err := rows.Scan(&c.ID, &c.Name, &c.Status); err != nil {
				return nil, err
			}
			out = append(out, c)
		}
		return out, rows.Err()
	})
}

func (a App) legacyCampaignSchedule(w http.ResponseWriter, r *http.Request) {
	a.legacyRead(w, r, "schedule:read", func(ctx context.Context, tx *sql.Tx) (any, error) {
		c, err := loadScheduleCampaign(ctx, tx, r.PathValue("id"), false)
		if err != nil {
			return nil, err
		}
		if c.Status != "active" {
			return nil, &apiError{status: http.StatusNotFound, code: "not_found"}
		}
		settings, err := loadScheduleSettings(ctx, tx, c.ID)
		if err != nil {
			return nil, err
		}
		slots, err := listCalendarSlots(ctx, tx, c.ID)
		if err != nil {
			return nil, err
		}
		contents, err := loadScheduleContent(ctx, tx, c.ID)
		if err != nil {
			return nil, err
		}
		now := time.Now().UTC()
		sessions := make([]legacyCampaignSession, 0)
		for _, slot := range slots {
			if slot.Cancelled || slot.Skipped || !slot.Start.After(now) {
				continue
			}
			view := scheduleSlotViewFor(slot, contents)
			sessions = append(sessions, legacyCampaignSession{
				ID:       slot.ID,
				Number:   slot.Number,
				StartsAt: slot.Start,
				Duration: slot.Duration,
				Title:    view.Title,
				Teaser:   view.Teaser,
			})
		}
		return legacyCampaignSchedule{
			legacyScheduleRoute: legacyRouteFor(c, settings),
			Sessions:            sessions,
		}, nil
	})
}

func (a App) legacyWorkflow(w http.ResponseWriter, r *http.Request) {
	a.legacyRead(w, r, "workflow:read", func(ctx context.Context, tx *sql.Tx) (any, error) {
		c, err := loadScheduleCampaign(ctx, tx, r.PathValue("id"), false)
		if err != nil {
			return nil, err
		}
		settings, err := loadScheduleSettings(ctx, tx, c.ID)
		if err != nil {
			return nil, err
		}
		rules, err := listRules(ctx, tx, c.ID)
		if err != nil {
			return nil, err
		}
		cast, err := listScheduleCast(ctx, tx, c.ID)
		if err != nil {
			return nil, err
		}
		legacyRules := make([]legacyRule, 0, len(rules))
		for _, rule := range rules {
			var ordinal *int
			if rule.Pattern == "monthly" {
				value := rule.MonthlyOrdinal
				ordinal = &value
			}
			legacyRules = append(legacyRules, legacyRule{
				CampaignID: c.ID,
				Effective:  rule.Effective,
				FirstDate:  rule.FirstDate,
				LocalTime:  rule.LocalTime,
				Timezone:   rule.Timezone,
				HonorsDST:  rule.HonorsDST,
				Duration:   rule.Duration,
				Pattern:    rule.Pattern,
				Ordinal:    ordinal,
			})
		}
		sort.Slice(legacyRules, func(i, j int) bool {
			return legacyRules[i].Effective > legacyRules[j].Effective
		})
		legacyCast := make([]legacyCastMember, 0, len(cast))
		for _, member := range cast {
			companions := member.Companions
			if companions == nil {
				companions = []scheduleCastCompanion{}
			}
			legacyCast = append(legacyCast, legacyCastMember{
				CampaignID:    c.ID,
				ID:            member.ID,
				CharacterName: member.Character,
				DiscordName:   member.DiscordName,
				DiscordID:     member.DiscordID,
				RealName:      member.RealName,
				Retired:       member.Retired,
				IsGM:          member.IsGM,
				Companions:    companions,
			})
		}
		return legacyWorkflowView{
			ID:          c.ID,
			Name:        c.Name,
			TitlePrefix: settings.TitlePrefix,
			ShortName:   c.ShortName,
			System:      c.System,
			Status:      c.Status,
			Description: c.Description,
			StartNumber: c.StartNumber,
			Routing:     legacyRouteFor(c, settings).Routing,
			Settings:    legacySettingsFor(settings),
			Rules:       legacyRules,
			Cast:        legacyCast,
		}, nil
	})
}

type legacyContentValue struct {
	title        string
	teaser       string
	titleManual  bool
	teaserManual bool
}

func legacySessionContents(ctx context.Context, tx *sql.Tx, campaignID string) (map[int]legacyContentValue, error) {
	contentRows, err := tx.QueryContext(ctx, `
		select number, coalesce(title, ''), coalesce(teaser, ''),
			title_manual, teaser_manual
		from content
		where campaign_id = $1`, campaignID)
	if err != nil {
		return nil, err
	}
	defer contentRows.Close()

	out := make(map[int]legacyContentValue)
	for contentRows.Next() {
		var number int
		var value legacyContentValue
		if err := contentRows.Scan(
			&number, &value.title, &value.teaser,
			&value.titleManual, &value.teaserManual,
		); err != nil {
			return nil, err
		}
		out[number] = value
	}
	if err := contentRows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (a App) legacySessions(w http.ResponseWriter, r *http.Request) {
	a.legacyRead(w, r, "workflow:read", func(ctx context.Context, tx *sql.Tx) (any, error) {
		offset := 0
		if raw := r.URL.Query().Get("offset"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 || n > 100000 || strconv.Itoa(n) != raw {
				return nil, &apiError{status: http.StatusBadRequest, code: "invalid_request"}
			}
			offset = n
		}
		c, err := loadScheduleCampaign(ctx, tx, r.PathValue("id"), false)
		if err != nil {
			return nil, err
		}
		slots, err := listCalendarSlots(ctx, tx, c.ID)
		if err != nil {
			return nil, err
		}
		contents, err := legacySessionContents(ctx, tx, c.ID)
		if err != nil {
			return nil, err
		}
		filtered := make([]CalendarSlot, 0, len(slots))
		for _, slot := range slots {
			if !slot.Cancelled {
				filtered = append(filtered, slot)
			}
		}
		sort.Slice(filtered, func(i, j int) bool {
			if !filtered[i].Start.Equal(filtered[j].Start) {
				return filtered[i].Start.After(filtered[j].Start)
			}
			if filtered[i].Date != filtered[j].Date {
				return filtered[i].Date > filtered[j].Date
			}
			return filtered[i].ID > filtered[j].ID
		})
		if offset > len(filtered) {
			offset = len(filtered)
		}
		end := offset + 100
		if end > len(filtered) {
			end = len(filtered)
		}
		more := end < len(filtered)
		rows := make([]legacySession, 0, end-offset)
		for _, slot := range filtered[offset:end] {
			var content *legacySessionContent
			if slot.Number != nil {
				value := contents[*slot.Number]
				content = &legacySessionContent{
					CampaignID:   c.ID,
					Number:       *slot.Number,
					Title:        value.title,
					Teaser:       value.teaser,
					TitleManual:  value.titleManual,
					TeaserManual: value.teaserManual,
				}
			}
			rows = append(rows, legacySession{
				ID:          slot.ID,
				Date:        slot.Date,
				StartsAt:    slot.Start,
				Duration:    slot.Duration,
				Skipped:     slot.Skipped,
				Extra:       slot.Extra,
				SessionZero: slot.SessionZero,
				Number:      slot.Number,
				Content:     content,
				Processing: legacyPendingProcessing{
					Status:   "pending",
					Attempts: 0,
				},
			})
		}
		return struct {
			Rows []legacySession `json:"rows"`
			More bool            `json:"more"`
		}{Rows: rows, More: more}, nil
	})
}
