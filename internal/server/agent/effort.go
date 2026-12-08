package agent

import (
	"context"
	"database/sql"

	"github.com/ivoras/harlequin/internal/server/userconfig"
	"github.com/ivoras/harlequin/internal/shared/types"
)

// resolveEffort picks the reasoning effort to send with a chat turn: the one
// sent with the prompt, else the user's saved choice (Telegram, cron and older
// clients send none), else "" so each model uses its configured effort. The
// saved value is user-editable, so it is checked.
func resolveEffort(ctx context.Context, userDB *sql.DB, picked string) string {
	if types.ValidReasoningEffort(picked) {
		return picked
	}
	if saved, ok, _ := userconfig.NewStore().Get(ctx, userDB, userconfig.KeyReasoningEffort); ok && types.ValidReasoningEffort(saved) {
		return saved
	}
	return ""
}
