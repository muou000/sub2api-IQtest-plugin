package main

import (
	"encoding/json"
	"os"
	"time"
)

const probeLogLimit = 2 << 20

type loggedProbe struct {
	Model     string `json:"model"`
	Status    string `json:"status"`
	ElapsedMS int64  `json:"elapsed_ms"`
	probeDiagnostic
}

type loggedGroup struct {
	ID      int64         `json:"group_id"`
	Error   string        `json:"error,omitempty"`
	Results []loggedProbe `json:"results,omitempty"`
}

func writeProbeLog(path string, record runRecord) error {
	entry := struct {
		StartedAt   time.Time     `json:"started_at"`
		CompletedAt time.Time     `json:"completed_at"`
		Error       string        `json:"error,omitempty"`
		Groups      []loggedGroup `json:"groups,omitempty"`
	}{StartedAt: record.StartedAt, CompletedAt: record.CompletedAt, Error: record.Error}
	for _, group := range record.Groups {
		report := loggedGroup{ID: group.GroupID, Error: group.Error}
		for _, result := range group.Results {
			report.Results = append(report.Results, loggedProbe{
				Model: result.Model, Status: result.Status, ElapsedMS: result.ElapsedMS,
				probeDiagnostic: result.diagnostic,
			})
		}
		entry.Groups = append(entry.Groups, report)
	}
	if info, err := os.Stat(path); err == nil && info.Size() >= probeLogLimit {
		if err := os.Rename(path, path+".1"); err != nil {
			return err
		}
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(file).Encode(entry); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
