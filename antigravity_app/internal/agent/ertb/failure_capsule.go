package ertb

import "encoding/json"

// CompactFailureCapsule is a safe projection of an existing rejection, not a
// parser, repair executor or success receipt. Raw detail/payload stays excluded.
// JSON pointer is used when schema validation has no original wire byte span.
func (e ERTBProtocolError) CompactFailureCapsule() string {
	guidance := "Correct the rejected call against the disclosed schema; no tool in this batch executed. Do not replay prior completed or UNKNOWN operations."
	if e.Code == "ACTION_OUT_OF_SCOPE" || e.Code == "TARGET_OUT_OF_SCOPE" || e.Code == "ACTION_SCOPE_EXPIRED" || e.Code == "APPROVAL_REQUIRED" {
		guidance = "The host denied this batch. Stay within the current grant or stop; do not repeat the denied operation."
	}
	data, _ := json.Marshal(struct {
		Code      string `json:"code"`
		CallIndex *int   `json:"call_index,omitempty"`
		CallID    string `json:"call_id,omitempty"`
		Location  string `json:"argument_pointer,omitempty"`
		Expected  string `json:"expected_type,omitempty"`
		Actual    string `json:"actual_type,omitempty"`
		Executed  bool   `json:"turn_batch_executed"`
		Guidance  string `json:"guidance"`
	}{e.Code, e.CallIndex, e.CallID, e.ArgumentPath, e.ExpectedType, e.ActualType, false, guidance})
	return string(data)
}
