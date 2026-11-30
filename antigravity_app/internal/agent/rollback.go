package agent

func (h *AgentRuntime) rollbackCheckpointTruthfully(session string, cp *Checkpoint) error {
	if cp == nil || h.checkpoints == nil {
		return nil
	}
	if err := h.checkpoints.Rollback(cp.ID); err != nil {
		h.emit("error", session, "Rollback failed or incomplete; inspect the checkpoint and workspace before retrying.")
		return err
	}
	h.emit("status", session, StatusRolledBack)
	h.emit("status", session, "Repair limit reached. The workspace was rolled back to its saved checkpoint.")
	return nil
}
