// SPDX-License-Identifier: GPL-3.0-or-later

package editorial

const (
	EditStatusJSONBytes = 1 << 10
	EditStatusMissing   = "not_found"
)

type EditStatusClaim struct {
	ID       string `json:"id"`
	RunID    string `json:"runId"`
	ActionID string `json:"actionId"`
}

type EditStatusResult struct {
	Status string `json:"status"`
}

func (v *EditStatusClaim) UnmarshalJSON(data []byte) error {
	type plain EditStatusClaim
	var value plain
	if err := strictJSON(string(data), &value); err != nil {
		return err
	}
	*v = EditStatusClaim(value)
	return nil
}

func (v *EditStatusResult) UnmarshalJSON(data []byte) error {
	type plain EditStatusResult
	var value plain
	if err := strictJSON(string(data), &value); err != nil {
		return err
	}
	*v = EditStatusResult(value)
	return nil
}

func ValidEditStatusClaim(claim EditStatusClaim) bool {
	return validManagedSHA256(claim.ID) &&
		validManagedSHA256(claim.RunID) &&
		validManagedSHA256(claim.ActionID)
}

func ValidEditStatusResult(result EditStatusResult) bool {
	if result.Status == EditStatusMissing {
		return true
	}
	return ValidEditOutcome(EditOutcome{Status: result.Status})
}
