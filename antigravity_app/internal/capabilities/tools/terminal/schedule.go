// TỆP: internal/capabilities/tools/terminal/schedule.go
// MỤC ĐÍCH: Quản lý bộ lập lịch hẹn giờ một lần (timer), lập lịch định kỳ (cron) và chạy script nền.

package terminal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	_ "time/tzdata"
	"ttgide/internal/capabilities"
	"ttgide/internal/logger"
)

// --- schedule.go ---
// [CronCreateRequest] Cấu trúc dữ liệu (struct) biểu diễn lịch hẹn tự động (Cron) create request (internal/capabilities/tools/terminal/schedule.go).
type CronCreateRequest struct {
	ID               string
	Name             string
	Expression       string
	Prompt           string
	ModelConfigID    string
	Timezone         string
	SkillNames       []string
	ContextFrom      []string
	ScriptPath       string
	NoAgent          bool
	RepeatCount      int
	DeliveryTarget   string
	DeliveryPath     string
	WorkingDirectory string
	InstructionFiles []string
	Webhook          bool
}

type CronScheduleCreator func(context.Context, CronCreateRequest) (string, error)
type OneShotTimerCreator func(context.Context, string, string, string, int) (string, error)
type CronScheduleManager func(context.Context, string, map[string]any) (string, error)

// [CronScheduleHandlers] Cấu trúc dữ liệu (struct) biểu diễn lịch hẹn tự động (Cron) lịch trình hẹn giờ handlers (internal/capabilities/tools/terminal/schedule.go).
type CronScheduleHandlers struct {
	Create      CronScheduleCreator
	CreateTimer OneShotTimerCreator
	Manage      CronScheduleManager
}

// RegisterScheduleTool provides one-shot timers and durable recurring schedules when a host scheduler is configured.
// [RegisterScheduleTool] Tác dụng: Đăng ký năng lực / công cụ lịch trình hẹn giờ công cụ (Tool Call) | Gọi tới: m.Register, manageCron, stringArg, CronLocation, NextCronTimeInLocation, ParseRepeatCount, CompactScheduleName, ParseCronSkillNames, ParseCronContextFrom, ParseCronInstructionFiles, createCron, parseDurationSeconds, createTimer, reserveTaskSlot, newTaskID, context.WithCancel, addTask.
func RegisterScheduleTool(m *capabilities.Manager, configurations ...CronScheduleHandlers) {
	var createCron CronScheduleCreator
	var createTimer OneShotTimerCreator
	var manageCron CronScheduleManager
	if len(configurations) > 0 {
		createCron, createTimer, manageCron = configurations[0].Create, configurations[0].CreateTimer, configurations[0].Manage
	}
	contextFromSchema := map[string]any{"description": "Inject the latest completed output from these cron job IDs or names before this job's prompt. Accepts one ID/name or an array. Use 'self' to continue from this job's previous output.", "anyOf": []any{
		map[string]any{"type": "string"},
		map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
	}}
	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "schedule",
			Description: "Create one-time timers and recurring cron jobs (optionally limited by RepeatCount), attach skills, pin a model, or run a workspace script without an agent. Inspect scheduler health or list, pause, resume, edit, run now, and delete jobs. Recurring jobs keep a persistent session.",
			Category:    "terminal",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"Action":            map[string]any{"type": "string", "enum": []string{"create", "health", "list", "delete", "pause", "resume", "edit", "run_now"}, "description": "Schedule operation; default is create."},
					"DurationSeconds":   map[string]any{"type": "integer", "minimum": 1, "maximum": 31536000, "description": "Delay for a one-time timer, in seconds."},
					"CronExpression":    map[string]any{"type": "string", "description": "Optional five-field cron expression: minute hour day month weekday."},
					"Timezone":          map[string]any{"type": "string", "description": "IANA time zone for recurring jobs. Defaults to the time zone of this request, or the host zone if none is available."},
					"RepeatCount":       map[string]any{"type": "integer", "minimum": 1, "maximum": 100000, "description": "Optional total scheduled executions. Omit for an unlimited recurring schedule."},
					"ModelConfigID":     map[string]any{"type": "string", "description": "Optional saved model configuration ID to pin this schedule to. Omit to follow the currently selected model."},
					"SkillNames":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional ordered skill names from skills_list to load before each recurring job prompt."},
					"Skills":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Alias for SkillNames; replaces the ordered skills attached to a cron job."},
					"Skill":             map[string]any{"type": "string", "description": "Attach one skill by its exact skills_list name."},
					"skill":             map[string]any{"type": "string", "description": "Compatibility alias for Skill."},
					"Script":            map[string]any{"type": "string", "description": "For NoAgent jobs, script file under .ttgide/cron-scripts (only .py, .sh, .bash)."},
					"script":            map[string]any{"type": "string", "description": "Compatibility alias for Script."},
					"NoAgent":           map[string]any{"type": "boolean", "description": "Run Script on schedule and deliver stdout without calling a model."},
					"no_agent":          map[string]any{"type": "boolean", "description": "Compatibility alias for NoAgent."},
					"ContextFrom":       contextFromSchema,
					"context_from":      contextFromSchema,
					"DeliveryTarget":    map[string]any{"type": "string", "enum": []string{"session", "file"}, "description": "Where to deliver results. Defaults to the persistent cron session."},
					"DeliveryPath":      map[string]any{"type": "string", "description": "Workspace-relative Markdown path; required for file delivery."},
					"WorkingDirectory":  map[string]any{"type": "string", "description": "Optional job working directory relative to the workspace; every command and file tool in that run starts here."},
					"working_directory": map[string]any{"type": "string", "description": "Compatibility alias for WorkingDirectory."},
					"InstructionFiles":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional workspace-relative Markdown files loaded into this job's prompt before each run."},
					"instruction_files": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Compatibility alias for InstructionFiles."},
					"Webhook":           map[string]any{"type": "boolean", "description": "Expose this job to a loopback external trigger. Returns a per-job URL and bearer token; requests must carry the token and a unique X-TTG-Delivery header."},
					"webhook":           map[string]any{"type": "boolean", "description": "Compatibility alias for Webhook."},
					"Name":              map[string]any{"type": "string", "description": "Short schedule label."},
					"ScheduleID":        map[string]any{"type": "string", "description": "Schedule ID required for management actions."},
					"Prompt":            map[string]any{"type": "string", "description": "Notification text delivered to the originating session when the timer fires."},
				},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			action, _ := args["Action"].(string)
			if action == "" {
				action, _ = args["action"].(string)
			}
			if action == "" {
				action = "create"
			}
			action = strings.ToLower(strings.TrimSpace(action))
			if action == "health" || action == "list" || action == "delete" || action == "pause" || action == "resume" || action == "edit" || action == "run_now" {
				if manageCron == nil {
					return "", fmt.Errorf("recurring schedule service is unavailable")
				}
				return manageCron(ctx, action, args)
			}
			if action != "create" {
				return "", fmt.Errorf("unsupported schedule action %q", action)
			}
			prompt, _ := args["Prompt"].(string)
			if prompt == "" {
				prompt, _ = args["prompt"].(string)
			}
			noAgent, _ := args["NoAgent"].(bool)
			if raw, exists := args["no_agent"]; exists {
				var ok bool
				noAgent, ok = raw.(bool)
				if !ok {
					return "", fmt.Errorf("NoAgent must be a boolean")
				}
			}
			scriptPath := stringArg(args, "Script")
			if scriptPath == "" {
				scriptPath = stringArg(args, "script")
			}
			if noAgent && strings.TrimSpace(scriptPath) == "" {
				return "", fmt.Errorf("Script is required when NoAgent is true")
			}
			if !noAgent && scriptPath != "" {
				return "", fmt.Errorf("Script currently requires NoAgent=true")
			}
			if !noAgent && strings.TrimSpace(prompt) == "" {
				return "", fmt.Errorf("missing required parameter 'Prompt'")
			}

			cronExpr, _ := args["CronExpression"].(string)
			if cronExpr == "" {
				cronExpr, _ = args["cron_expression"].(string)
			}
			if cronExpr != "" {
				if createCron == nil {
					return "", fmt.Errorf("recurring schedule service is unavailable")
				}
				timezone, _ := args["Timezone"].(string)
				if timezone == "" {
					timezone, _ = args["timezone"].(string)
				}
				if strings.TrimSpace(timezone) == "" {
					timezone = capabilities.RequestTimeZone(ctx).String()
				}
				location, err := CronLocation(timezone)
				if err != nil {
					return "", err
				}
				if _, err := NextCronTimeInLocation(cronExpr, time.Now(), location); err != nil {
					return "", err
				}
				repeatCount := 0
				if raw, exists := args["RepeatCount"]; exists {
					repeatCount, err = ParseRepeatCount(raw)
					if err != nil {
						return "", err
					}
				} else if raw, exists := args["repeat_count"]; exists {
					repeatCount, err = ParseRepeatCount(raw)
					if err != nil {
						return "", err
					}
				}
				deliveryTarget := strings.ToLower(strings.TrimSpace(stringArg(args, "DeliveryTarget")))
				if deliveryTarget == "" {
					deliveryTarget = strings.ToLower(strings.TrimSpace(stringArg(args, "delivery_target")))
				}
				if deliveryTarget == "" {
					deliveryTarget = "session"
				}
				if deliveryTarget != "session" && deliveryTarget != "file" {
					return "", fmt.Errorf("DeliveryTarget must be 'session' or 'file'")
				}
				deliveryPath := stringArg(args, "DeliveryPath")
				if deliveryPath == "" {
					deliveryPath = stringArg(args, "delivery_path")
				}
				if deliveryTarget == "file" && strings.TrimSpace(deliveryPath) == "" {
					return "", fmt.Errorf("DeliveryPath is required when DeliveryTarget is 'file'")
				}
				name, _ := args["Name"].(string)
				if name == "" {
					name = CompactScheduleName(prompt)
					if noAgent {
						name = CompactScheduleName(scriptPath)
					}
				}
				modelConfigID := ""
				for _, key := range []string{"ModelConfigID", "model_config_id", "modelConfigId"} {
					if raw, exists := args[key]; exists {
						value, ok := raw.(string)
						if !ok {
							return "", fmt.Errorf("%s must be a model configuration ID string", key)
						}
						modelConfigID = strings.TrimSpace(value)
						break
					}
				}
				skillNames, err := ParseCronSkillNames(args)
				if err != nil {
					return "", err
				}
				contextFrom, err := ParseCronContextFrom(args)
				if err != nil {
					return "", err
				}
				workingDirectory := strings.TrimSpace(stringArg(args, "WorkingDirectory"))
				if workingDirectory == "" {
					workingDirectory = strings.TrimSpace(stringArg(args, "working_directory"))
				}
				instructionFiles, err := ParseCronInstructionFiles(args)
				if err != nil {
					return "", err
				}
				if noAgent && len(skillNames) > 0 {
					return "", fmt.Errorf("NoAgent jobs cannot attach skills")
				}
				if noAgent && len(contextFrom) > 0 {
					return "", fmt.Errorf("NoAgent jobs cannot consume model context")
				}
				if noAgent && len(instructionFiles) > 0 {
					return "", fmt.Errorf("NoAgent jobs cannot load instruction files")
				}
				webhook, _ := args["Webhook"].(bool)
				if raw, exists := args["webhook"]; exists {
					value, ok := raw.(bool)
					if !ok {
						return "", fmt.Errorf("Webhook must be a boolean")
					}
					webhook = value
				}
				if webhook && noAgent {
					return "", fmt.Errorf("NoAgent jobs cannot expose a webhook trigger")
				}
				return createCron(ctx, CronCreateRequest{
					ID: newTaskID("cron"), Name: name, Expression: cronExpr, Prompt: prompt,
					ModelConfigID: modelConfigID, Timezone: timezone, SkillNames: skillNames, ContextFrom: contextFrom,
					ScriptPath: scriptPath, NoAgent: noAgent, RepeatCount: repeatCount,
					DeliveryTarget: deliveryTarget, DeliveryPath: deliveryPath,
					WorkingDirectory: workingDirectory, InstructionFiles: instructionFiles, Webhook: webhook,
				})
			}
			if noAgent {
				return "", fmt.Errorf("NoAgent scripts require a recurring CronExpression")
			}

			duration := args["DurationSeconds"]
			if duration == nil {
				duration = args["duration_seconds"]
			}
			seconds, err := parseDurationSeconds(duration)
			if err != nil {
				return "", err
			}
			if createTimer != nil {
				return createTimer(ctx, newTaskID("timer"), prompt, stringArg(args, "_session_id"), seconds)
			}
			releaseTaskSlot, err := reserveTaskSlot()
			if err != nil {
				return "", err
			}

			taskID := newTaskID("timer")
			timerCtx, cancel := context.WithCancel(context.Background())
			task := &BackgroundTask{
				ID:             taskID,
				SessionID:      stringArg(args, "_session_id"),
				Command:        fmt.Sprintf("One-shot timer (%ds): %s", seconds, prompt),
				StartTime:      time.Now(),
				Buffer:         &boundedBuffer{},
				cancel:         cancel,
				IsBackgrounded: true,
			}
			addTask(task)
			globalTaskManager.mu.RLock()
			_, readbackOK := globalTaskManager.tasks[taskID]
			globalTaskManager.mu.RUnlock()
			capabilities.RecordScheduleEvidence(ctx, capabilities.ScheduleEvidence{
				ScheduleID:       taskID,
				Kind:             "timer",
				Action:           "create",
				Enabled:          true,
				NextRunUTC:       time.Now().Add(time.Duration(seconds) * time.Second).UTC().Format(time.RFC3339),
				StateDigest:      capabilities.ExecutionDigest(map[string]any{"id": taskID, "seconds": seconds, "prompt": prompt}),
				ReadbackVerified: readbackOK,
			})

			go func() {
				defer releaseTaskSlot()
				timer := time.NewTimer(time.Duration(seconds) * time.Second)
				defer timer.Stop()
				select {
				case <-timer.C:
					if timerCtx.Err() != nil {
						markTimerCanceled(task, timerCtx.Err())
						return
					}
					task.mu.Lock()
					task.Done = true
					task.Buffer.WriteString(fmt.Sprintf("\n[TIMER FIRED] %s\nPrompt: %s\n", time.Now().Format(time.RFC3339), prompt))
					task.mu.Unlock()
					globalTaskManager.mu.RLock()
					callback := globalTaskManager.onComplete
					globalTaskManager.mu.RUnlock()
					if callback != nil {
						callback(task)
					}
				case <-timerCtx.Done():
					markTimerCanceled(task, timerCtx.Err())
				}
			}()

			return fmt.Sprintf("One-time timer %q scheduled for %d seconds.", taskID, seconds), nil
		},
	})
}

// [ParseRepeatCount] Tác dụng: Phân tích cú pháp (parse) dữ liệu repeat count | Tệp: internal/capabilities/tools/terminal/schedule.go.
func ParseRepeatCount(value any) (int, error) {
	var count int
	switch v := value.(type) {
	case int:
		count = v
	case int64:
		count = int(v)
	case float64:
		if v != float64(int(v)) {
			return 0, fmt.Errorf("RepeatCount must be an integer")
		}
		count = int(v)
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, fmt.Errorf("invalid RepeatCount: %w", err)
		}
		count = parsed
	default:
		return 0, fmt.Errorf("RepeatCount must be an integer")
	}
	if count < 1 || count > 100000 {
		return 0, fmt.Errorf("RepeatCount must be between 1 and 100000")
	}
	return count, nil
}

// [ParseCronSkillNames] Tác dụng: Phân tích cú pháp (parse) dữ liệu lịch hẹn tự động (Cron) kỹ năng chuyên môn (Skill) names | Gọi tới: filepath.IsAbs, filepath.FromSlash, filepath.VolumeName.
func ParseCronSkillNames(args map[string]any) ([]string, error) {
	var raw any
	var exists bool
	for _, key := range []string{"SkillNames", "skill_names", "skillNames", "Skills", "skills"} {
		if raw, exists = args[key]; exists {
			break
		}
	}
	if !exists {
		if raw, exists = args["Skill"]; !exists {
			raw, exists = args["skill"]
		}
		if exists {
			name, ok := raw.(string)
			if !ok {
				return nil, fmt.Errorf("Skill must be a skill name string")
			}
			raw = []any{name}
		}
	}
	if !exists || raw == nil {
		return nil, nil
	}
	values, ok := raw.([]any)
	if !ok {
		if typed, typedOK := raw.([]string); typedOK {
			values = make([]any, len(typed))
			for i := range typed {
				values[i] = typed[i]
			}
		} else {
			return nil, fmt.Errorf("SkillNames must be an array of skill name strings")
		}
	}
	if len(values) > 8 {
		return nil, fmt.Errorf("SkillNames supports at most 8 attached skills")
	}
	seen := make(map[string]bool, len(values))
	names := make([]string, 0, len(values))
	for _, value := range values {
		name, ok := value.(string)
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			return nil, fmt.Errorf("SkillNames entries must be non-empty strings")
		}
		name = strings.ReplaceAll(name, `\`, "/")
		if strings.HasPrefix(name, "/") || strings.Contains(name, ":") || filepath.IsAbs(filepath.FromSlash(name)) || filepath.VolumeName(filepath.FromSlash(name)) != "" {
			return nil, fmt.Errorf("invalid skill name %q", name)
		}
		for _, part := range strings.Split(name, "/") {
			if part == "" || part == "." || part == ".." {
				return nil, fmt.Errorf("invalid skill name %q", name)
			}
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	return names, nil
}

// ParseCronInstructionFiles validates the job's extra instruction-file list.
// [ParseCronInstructionFiles] Tác dụng: Phân tích cú pháp (parse) dữ liệu lịch hẹn tự động (Cron) instruction danh sách tệp tin | Gọi tới: filepath.Clean, filepath.IsLocal, filepath.IsAbs, filepath.VolumeName, filepath.ToSlash.
func ParseCronInstructionFiles(args map[string]any) ([]string, error) {
	var raw any
	var exists bool
	for _, key := range []string{"InstructionFiles", "instruction_files", "instructionFiles"} {
		if raw, exists = args[key]; exists {
			break
		}
	}
	if !exists || raw == nil {
		return nil, nil
	}
	values, ok := raw.([]any)
	if !ok {
		if typed, typedOK := raw.([]string); typedOK {
			values = make([]any, len(typed))
			for i := range typed {
				values[i] = typed[i]
			}
		} else if single, stringOK := raw.(string); stringOK {
			values = []any{single}
		} else {
			return nil, fmt.Errorf("InstructionFiles must be an array of workspace-relative paths")
		}
	}
	if len(values) > 16 {
		return nil, fmt.Errorf("InstructionFiles supports at most 16 files")
	}
	seen := make(map[string]bool, len(values))
	files := make([]string, 0, len(values))
	for _, value := range values {
		entry, ok := value.(string)
		entry = strings.TrimSpace(entry)
		if !ok || entry == "" {
			return nil, fmt.Errorf("InstructionFiles entries must be non-empty strings")
		}
		clean := filepath.Clean(strings.ReplaceAll(entry, `\`, "/"))
		if clean == "." || !filepath.IsLocal(clean) || filepath.IsAbs(clean) || filepath.VolumeName(clean) != "" {
			return nil, fmt.Errorf("invalid instruction file path %q", entry)
		}
		// Store workspace-relative slash paths, matching WorkingDirectory.
		clean = filepath.ToSlash(clean)
		if seen[clean] {
			continue
		}
		seen[clean] = true
		files = append(files, clean)
	}
	return files, nil
}

// [ParseCronContextFrom] Tác dụng: Phân tích cú pháp (parse) dữ liệu lịch hẹn tự động (Cron) ngữ cảnh hội thoại from | Tệp: internal/capabilities/tools/terminal/schedule.go.
func ParseCronContextFrom(args map[string]any) ([]string, error) {
	var raw any
	var exists bool
	for _, key := range []string{"ContextFrom", "context_from", "contextFrom"} {
		if raw, exists = args[key]; exists {
			break
		}
	}
	if !exists || raw == nil {
		return nil, nil
	}
	values, ok := raw.([]any)
	if !ok {
		if name, stringOK := raw.(string); stringOK {
			values = []any{name}
		} else if typed, typedOK := raw.([]string); typedOK {
			values = make([]any, len(typed))
			for i := range typed {
				values[i] = typed[i]
			}
		} else {
			return nil, fmt.Errorf("ContextFrom must be a string or array of job IDs/names")
		}
	}
	seen := make(map[string]bool, len(values))
	var sources []string
	for _, value := range values {
		name, ok := value.(string)
		name = strings.TrimSpace(name)
		if !ok || name == "" || len([]rune(name)) > 200 {
			return nil, fmt.Errorf("ContextFrom entries must be non-empty job IDs or names up to 200 characters")
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		sources = append(sources, name)
	}
	return sources, nil
}

// [CompactScheduleName] Tác dụng: Nén gọn ngữ cảnh / dữ liệu lịch trình hẹn giờ name | Tệp: internal/capabilities/tools/terminal/schedule.go.
func CompactScheduleName(prompt string) string {
	name := strings.Join(strings.Fields(prompt), " ")
	if len([]rune(name)) > 64 {
		name = string([]rune(name)[:64])
	}
	return name
}

// [parseDurationSeconds] Tác dụng: Phân tích cú pháp (parse) dữ liệu duration seconds | Tệp: internal/capabilities/tools/terminal/schedule.go.
func parseDurationSeconds(value any) (int, error) {
	var seconds int
	switch v := value.(type) {
	case float64:
		if v > float64(365*24*60*60) {
			return 0, fmt.Errorf("DurationSeconds exceeds the one-year maximum")
		}
		seconds = int(v)
	case int:
		seconds = v
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, fmt.Errorf("invalid DurationSeconds: %w", err)
		}
		seconds = parsed
	default:
		return 0, fmt.Errorf("DurationSeconds must be a number of seconds")
	}
	if seconds <= 0 {
		return 0, fmt.Errorf("DurationSeconds must be greater than zero")
	}
	if seconds > 365*24*60*60 {
		return 0, fmt.Errorf("DurationSeconds exceeds the one-year maximum")
	}
	return seconds, nil
}

// [markTimerCanceled] Tác dụng: Xử lý nghiệp vụ mark bộ đếm hẹn giờ canceled | Tệp: internal/capabilities/tools/terminal/schedule.go.
func markTimerCanceled(task *BackgroundTask, err error) {
	task.mu.Lock()
	task.Done = true
	task.Canceled = true
	task.Err = err
	task.mu.Unlock()
}

// [stringArg] Tác dụng: Xử lý nghiệp vụ string arg | Tệp: internal/capabilities/tools/terminal/schedule.go.
func stringArg(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return value
}

// --- cron.go ---
// [CronSchedule] Cấu trúc dữ liệu (struct) biểu diễn lịch hẹn tự động (Cron) lịch trình hẹn giờ (internal/capabilities/tools/terminal/schedule.go).
type CronSchedule struct {
	ID               string    `json:"id"`
	Name             string    `json:"name"`
	Expression       string    `json:"expression"`
	Timezone         string    `json:"timezone"`
	DeliveryTarget   string    `json:"deliveryTarget"`
	DeliveryPath     string    `json:"deliveryPath,omitempty"`
	OneShot          bool      `json:"oneShot,omitempty"`
	Prompt           string    `json:"prompt"`
	ScriptPath       string    `json:"scriptPath,omitempty"`
	WorkingDirectory string    `json:"workingDirectory,omitempty"`
	InstructionFiles []string  `json:"instructionFiles,omitempty"`
	WebhookToken     string    `json:"-"`
	NoAgent          bool      `json:"noAgent,omitempty"`
	ModelConfigID    string    `json:"modelConfigId,omitempty"`
	SkillNames       []string  `json:"skillNames,omitempty"`
	ContextFrom      []string  `json:"contextFrom,omitempty"`
	SessionID        string    `json:"sessionId"`
	WorkspacePath    string    `json:"workspacePath"`
	NextRun          time.Time `json:"nextRun"`
	OccurrenceAt     time.Time `json:"-"`
	RetryAt          time.Time `json:"retryAt,omitempty"`
	LeaseUntil       time.Time `json:"leaseUntil,omitempty"`
	LeaseToken       string    `json:"-"`
	// FireSlot is the pending scheduled occurrence a run-now or webhook
	// trigger must preserve. ExtraFire marks a claim that is that extra run.
	FireSlot  time.Time `json:"-"`
	ExtraFire bool      `json:"-"`
	// ExtraPrompt is appended to Prompt for this one fire only; a webhook
	// payload rides here so it is never persisted onto the schedule.
	ExtraPrompt     string    `json:"-"`
	LastRun         time.Time `json:"lastRun,omitempty"`
	LastError       string    `json:"lastError,omitempty"`
	FailureCount    int       `json:"failureCount,omitempty"`
	RepeatCount     int       `json:"repeatCount,omitempty"`
	RepeatCompleted int       `json:"repeatCompleted,omitempty"`
	Enabled         bool      `json:"enabled"`
}

// [CronStore] Giao diện (interface) định nghĩa hợp đồng phương thức cho lịch hẹn tự động (Cron) store (internal/capabilities/tools/terminal/schedule.go).
type CronStore interface {
	SaveCronSchedule(CronSchedule) error
	ClaimDueCronSchedules(time.Time) ([]CronSchedule, error)
	ListCronSchedules() ([]CronSchedule, error)
	DeleteCronSchedule(string) error
	SetCronScheduleEnabled(string, bool) error
	UpdateCronSchedule(CronSchedule) error
	RecordCronScheduleFailure(string, string, time.Time, string, time.Time) error
	RecordCronScheduleSuccess(string, string, time.Time) error
	RenewCronScheduleLease(string, string, time.Time) error
	MarkCronScheduleDue(id string, pendingSlot, at time.Time) error
}

// FireNow makes an idle enabled job due immediately for external triggers.
// The scheduler's normal claim path still owns lease, retry and success rules.
// [CronScheduler.FireNow] Tác dụng: Xử lý nghiệp vụ fire now | Gọi tới: MarkCronScheduleDue, context.Background, s.runDue.
func (s *CronScheduler) FireNow(ctx context.Context, job CronSchedule) error {
	if s == nil || s.store == nil {
		return fmt.Errorf("cron scheduler is unavailable")
	}
	if job.ID == "" {
		return fmt.Errorf("webhook trigger requires a schedule ID")
	}
	// Claim the idle check before the store write: a concurrent tick that
	// already owns this job must not be handed a second run.
	s.mu.Lock()
	if s.running[job.ID] {
		s.mu.Unlock()
		return fmt.Errorf("schedule %q is already running", job.ID)
	}
	s.running[job.ID] = true
	s.mu.Unlock()
	if err := s.store.MarkCronScheduleDue(job.ID, job.NextRun, time.Now()); err != nil {
		s.mu.Lock()
		delete(s.running, job.ID)
		s.mu.Unlock()
		return err
	}
	s.mu.Lock()
	delete(s.running, job.ID)
	if extra := job.ExtraPrompt; extra != "" {
		s.extraPrompt[job.ID] = extra
	} else {
		delete(s.extraPrompt, job.ID)
	}
	base := s.baseCtx
	s.mu.Unlock()
	if base == nil {
		base = context.Background()
	}
	// Run on the scheduler lifetime, not the triggering request's: the
	// HTTP handler returns in milliseconds and would cancel the run.
	go s.runDue(base)
	return nil
}

// [CronSchedulerHealth] Cấu trúc dữ liệu (struct) biểu diễn lịch hẹn tự động (Cron) scheduler health (internal/capabilities/tools/terminal/schedule.go).
type CronSchedulerHealth struct {
	Running             bool      `json:"running"`
	Healthy             bool      `json:"healthy"`
	LastTickAt          time.Time `json:"lastTickAt,omitempty"`
	LastSuccessfulTick  time.Time `json:"lastSuccessfulTick,omitempty"`
	LastError           string    `json:"lastError,omitempty"`
	ConsecutiveFailures int       `json:"consecutiveFailures"`
	TotalTicks          uint64    `json:"totalTicks"`
	ActiveRuns          int       `json:"activeRuns"`
}

// [CronScheduler] Cấu trúc dữ liệu (struct) biểu diễn lịch hẹn tự động (Cron) scheduler (internal/capabilities/tools/terminal/schedule.go).
type CronScheduler struct {
	observe    func(capabilities.TaskContractV1)
	store      CronStore
	fire       func(context.Context, CronSchedule) error
	mu         sync.Mutex
	running    map[string]bool
	health     CronSchedulerHealth
	loopDone   chan struct{}
	runs       sync.WaitGroup
	runTimeout time.Duration
	// baseCtx is the scheduler lifetime. A triggered run must not be killed
	// when the triggering HTTP request returns.
	baseCtx context.Context
	// extraPrompt carries a per-fire prompt suffix (a webhook payload) to the
	// claimed run; consumed once, under mu.
	extraPrompt map[string]string
}

const cronRunTimeout = 3 * time.Minute
const cronNoAgentTimeout = time.Hour

// [NewCronScheduler] Tác dụng: Khởi tạo đối tượng mới cho lịch hẹn tự động (Cron) scheduler | Tệp: internal/capabilities/tools/terminal/schedule.go.
func NewCronScheduler(store CronStore, fire func(context.Context, CronSchedule) error) *CronScheduler {
	return &CronScheduler{
		store:       store,
		fire:        fire,
		running:     make(map[string]bool),
		runTimeout:  cronRunTimeout,
		extraPrompt: make(map[string]string),
	}
}

// [CronScheduler.Start] Tác dụng: Khởi chạy tiến trình start | Gọi tới: ticker.Stop, ctx.Err, s.runDue.
func (s *CronScheduler) Start(ctx context.Context) {
	if s == nil || s.store == nil || s.fire == nil || ctx == nil {
		return
	}
	s.mu.Lock()
	if s.health.Running {
		s.mu.Unlock()
		return
	}
	s.health.Running = true
	s.baseCtx = ctx
	done := make(chan struct{})
	s.loopDone = done
	s.mu.Unlock()
	go func() {
		defer func() {
			s.mu.Lock()
			s.health.Running = false
			s.mu.Unlock()
			close(done)
		}()
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			if ctx.Err() != nil {
				return
			}
			s.runDue(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// WaitForShutdown waits for the scheduler loop to stop claiming jobs and for
// every claimed run to finish its persistence step.
// [CronScheduler.WaitForShutdown] Tác dụng: Xử lý nghiệp vụ wait for shutdown | Gọi tới: context.Background, ctx.Err, Wait.
func (s *CronScheduler) WaitForShutdown(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	done := s.loopDone
	s.mu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	runsDone := make(chan struct{})
	go func() {
		s.runs.Wait()
		close(runsDone)
	}()
	select {
	case <-runsDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// [CronScheduler.runDue] Tác dụng: Chạy luồng xử lý due | Gọi tới: ClaimDueCronSchedules, err.Error, logger.Log, context.WithCancel, ticker.Stop, RenewCronScheduleLease, stopLease, context.WithTimeout, s.fire, cancelRun, cronRetryAt, RecordCronScheduleFailure, retryAt.IsZero, RecordCronScheduleSuccess.
func (s *CronScheduler) runDue(ctx context.Context) {
	if s == nil || s.store == nil || s.fire == nil {
		return
	}
	tickAt := time.Now()
	jobs, err := s.store.ClaimDueCronSchedules(tickAt)
	s.mu.Lock()
	previousError := s.health.LastError
	s.health.LastTickAt = tickAt
	s.health.TotalTicks++
	if err != nil {
		s.health.ConsecutiveFailures++
		s.health.LastError = err.Error()
	} else {
		s.health.LastSuccessfulTick = tickAt
		s.health.ConsecutiveFailures = 0
		s.health.LastError = ""
	}
	s.mu.Unlock()
	if err != nil {
		if err.Error() != previousError {
			logger.Log("ERROR", "Cron", fmt.Sprintf("scheduler tick failed: %v", err))
		}
		return
	}
	if previousError != "" {
		logger.Log("INFO", "Cron", "scheduler store tick recovered")
	}
	for _, job := range jobs {
		s.mu.Lock()
		if s.running[job.ID] {
			s.mu.Unlock()
			continue
		}
		if extra, ok := s.extraPrompt[job.ID]; ok {
			delete(s.extraPrompt, job.ID)
			job.Prompt += extra
		}
		s.running[job.ID] = true
		s.health.ActiveRuns = len(s.running)
		s.runs.Add(1)
		s.mu.Unlock()
		go func(job CronSchedule) {
			defer s.runs.Done()
			defer func() {
				s.mu.Lock()
				delete(s.running, job.ID)
				s.health.ActiveRuns = len(s.running)
				s.mu.Unlock()
			}()
			leaseCtx, stopLease := context.WithCancel(ctx)
			leaseDone := make(chan struct{})
			go func() {
				defer close(leaseDone)
				ticker := time.NewTicker(20 * time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-leaseCtx.Done():
						return
					case <-ticker.C:
						if err := s.store.RenewCronScheduleLease(job.ID, job.LeaseToken, time.Now().Add(time.Minute)); err != nil {
							logger.Log("ERROR", "Cron", fmt.Sprintf("renew schedule %s lease: %v", job.ID, err))
							stopLease()
							return
						}
					}
				}
			}()
			runTimeout := s.runTimeout
			if job.NoAgent && runTimeout < cronNoAgentTimeout {
				runTimeout = cronNoAgentTimeout
			}
			runCtx, cancelRun := context.WithTimeout(leaseCtx, runTimeout)
			runCtx, _ = capabilities.WithToolEvidenceSink(runCtx)
			if capabilities.TaskContractEnabled() {
				runCtx = capabilities.WithTaskExecution(runCtx, capabilities.StampTaskLink(CronObservationLink(runCtx, job)))
			}
			runErr := s.fire(runCtx, job)
			if runErr == nil && runCtx.Err() != nil {
				runErr = runCtx.Err()
			}
			cancelRun()
			stopLease()
			<-leaseDone
			if err := runErr; err != nil {
				now := time.Now()
				retryAt := cronRetryAt(now, job.FailureCount)
				if errors.Is(runErr, ErrCronScriptUnknownOutcome) || strings.Contains(runErr.Error(), "UNKNOWN_OUTCOME") {
					retryAt = time.Time{}
				}
				if storeErr := s.store.RecordCronScheduleFailure(job.ID, job.LeaseToken, now, err.Error(), retryAt); storeErr != nil {
					s.observeCronCompletion(runCtx, job, runErr, storeErr)
					logger.Log("ERROR", "Cron", fmt.Sprintf("schedule %s failed (%v), and failure state could not be saved: %v", job.ID, err, storeErr))
				} else if retryAt.IsZero() {
					s.observeCronCompletion(runCtx, job, runErr, nil)
					logger.Log("ERROR", "Cron", fmt.Sprintf("schedule %s paused after %d failed attempts: %v", job.ID, job.FailureCount+1, err))
				} else {
					s.observeCronCompletion(runCtx, job, runErr, nil)
					logger.Log("ERROR", "Cron", fmt.Sprintf("schedule %s failed; retry at %s: %v", job.ID, retryAt.Format(time.RFC3339), err))
				}
				return
			}
			if err := s.store.RecordCronScheduleSuccess(job.ID, job.LeaseToken, time.Now()); err != nil {
				s.observeCronCompletion(runCtx, job, nil, err)
				logger.Log("ERROR", "Cron", fmt.Sprintf("schedule %s succeeded but run status could not be saved: %v", job.ID, err))
			} else {
				s.observeCronCompletion(runCtx, job, nil, nil)
			}
		}(job)
	}
}

// [CronScheduler.Health] Tác dụng: Xử lý nghiệp vụ health | Gọi tới: IsZero.
func (s *CronScheduler) Health() CronSchedulerHealth {
	if s == nil {
		return CronSchedulerHealth{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	health := s.health
	health.ActiveRuns = len(s.running)
	health.Healthy = health.Running && health.ConsecutiveFailures == 0 && !health.LastTickAt.IsZero() && time.Since(health.LastTickAt) <= 45*time.Second
	return health
}

// [OverdueCronScheduleIDs] Tác dụng: Xử lý nghiệp vụ overdue lịch hẹn tự động (Cron) lịch trình hẹn giờ ids | Gọi tới: IsZero, After.
func OverdueCronScheduleIDs(jobs []CronSchedule, now time.Time) []string {
	var overdue []string
	for _, job := range jobs {
		if !job.Enabled || job.NextRun.IsZero() || job.NextRun.After(now) || job.LeaseUntil.After(now) || job.RetryAt.After(now) {
			continue
		}
		overdue = append(overdue, job.ID)
	}
	sort.Strings(overdue)
	return overdue
}

// [cronRetryAt] Tác dụng: Xử lý nghiệp vụ lịch hẹn tự động (Cron) retry at | Tệp: internal/capabilities/tools/terminal/schedule.go.
func cronRetryAt(now time.Time, failureCount int) time.Time {
	delays := [...]time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}
	if failureCount < 0 || failureCount >= len(delays) {
		return time.Time{}
	}
	return now.Add(delays[failureCount])
}

// [NextCronTime] Tác dụng: Xử lý nghiệp vụ next lịch hẹn tự động (Cron) time | Gọi tới: NextCronTimeInLocation, after.Location.
func NextCronTime(expression string, after time.Time) (time.Time, error) {
	return NextCronTimeInLocation(expression, after, after.Location())
}

// [NextCronTimeInLocation] Tác dụng: Xử lý nghiệp vụ next lịch hẹn tự động (Cron) time in location | Gọi tới: parseCron, Truncate, after.UTC, minute.In, cronMatches.
func NextCronTimeInLocation(expression string, after time.Time, location *time.Location) (time.Time, error) {
	if location == nil {
		return time.Time{}, fmt.Errorf("cron timezone is required")
	}
	fields, err := parseCron(expression)
	if err != nil {
		return time.Time{}, err
	}
	minute := after.UTC().Truncate(time.Minute).Add(time.Minute)
	for i := 0; i < 5*366*24*60; i++ {
		localMinute := minute.In(location)
		if cronMatches(fields, localMinute) {
			return localMinute, nil
		}
		minute = minute.Add(time.Minute)
	}
	return time.Time{}, fmt.Errorf("cron expression has no run time within five years")
}

// [CronLocation] Tác dụng: Xử lý nghiệp vụ lịch hẹn tự động (Cron) location | Tệp: internal/capabilities/tools/terminal/schedule.go.
func CronLocation(name string) (*time.Location, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.EqualFold(name, "Local") {
		return time.Local, nil
	}
	location, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("invalid cron timezone %q: %w", name, err)
	}
	return location, nil
}

// [cronField] Cấu trúc dữ liệu (struct) biểu diễn lịch hẹn tự động (Cron) field (internal/capabilities/tools/terminal/schedule.go).
type cronField struct {
	values map[int]bool
	wild   bool
}

// [parseCron] Tác dụng: Phân tích cú pháp (parse) dữ liệu lịch hẹn tự động (Cron) | Tệp: internal/capabilities/tools/terminal/schedule.go.
func parseCron(expression string) ([5]cronField, error) {
	var fields [5]cronField
	parts := strings.Fields(expression)
	if len(parts) != len(fields) {
		return fields, fmt.Errorf("cron expression must have five fields: minute hour day month weekday")
	}
	ranges := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	for i, part := range parts {
		values := make(map[int]bool)
		for _, item := range strings.Split(part, ",") {
			base, stepText, hasStep := strings.Cut(item, "/")
			step := 1
			if hasStep {
				parsed, err := strconv.Atoi(stepText)
				if err != nil || parsed <= 0 {
					return fields, fmt.Errorf("invalid cron step %q", item)
				}
				step = parsed
			}
			start, end := ranges[i][0], ranges[i][1]
			switch {
			case base == "*":
			case strings.Contains(base, "-"):
				bounds := strings.SplitN(base, "-", 2)
				var err error
				start, err = strconv.Atoi(bounds[0])
				if err != nil {
					return fields, fmt.Errorf("invalid cron field %q", item)
				}
				end, err = strconv.Atoi(bounds[1])
				if err != nil {
					return fields, fmt.Errorf("invalid cron field %q", item)
				}
			case hasStep:
				start, err := strconv.Atoi(base)
				if err != nil {
					return fields, fmt.Errorf("invalid cron field %q", item)
				}
				if i == 4 && start == 7 {
					start = 0
				}
			default:
				value, err := strconv.Atoi(base)
				if err != nil || value < ranges[i][0] || value > ranges[i][1] {
					return fields, fmt.Errorf("invalid cron field %q", item)
				}
				if i == 4 && value == 7 {
					value = 0
				}
				values[value] = true
				continue
			}
			if start < ranges[i][0] || end > ranges[i][1] || start > end {
				return fields, fmt.Errorf("cron field %q is outside its valid range", item)
			}
			for value := start; value <= end; value += step {
				if i == 4 && value == 7 {
					values[0] = true
				} else {
					values[value] = true
				}
			}
		}
		fields[i] = cronField{values: values, wild: part == "*" || strings.HasPrefix(part, "*/")}
	}
	return fields, nil
}

// [cronMatches] Tác dụng: Xử lý nghiệp vụ lịch hẹn tự động (Cron) matches | Gọi tới: at.Minute, at.Hour, at.Day, at.Month, at.Weekday.
func cronMatches(fields [5]cronField, at time.Time) bool {
	minute, hour, day, month, weekday := at.Minute(), at.Hour(), at.Day(), int(at.Month()), int(at.Weekday())
	if !fields[0].values[minute] || !fields[1].values[hour] || !fields[3].values[month] {
		return false
	}
	dayMatches, weekMatches := fields[2].values[day], fields[4].values[weekday]
	if !fields[2].wild && !fields[4].wild {
		return dayMatches || weekMatches
	}
	return dayMatches && weekMatches
}

// --- cron_script.go ---
const cronScriptTimeout = time.Hour
const cronScriptOutputLimit = 1 << 20

// ResolveCronScript confines scheduled scripts to the workspace's private script directory.
// [ResolveCronScript] Tác dụng: Phân giải và đối chiếu lịch hẹn tự động (Cron) script | Gọi tới: filepath.IsAbs, filepath.IsLocal, filepath.Ext, filepath.Abs, filepath.EvalSymlinks, ensureCronScriptDir, withinDirectory, os.Stat, IsRegular, info.Size.
func ResolveCronScript(workspace, name string) (string, error) {
	if strings.TrimSpace(workspace) == "" {
		return "", fmt.Errorf("cron script workspace is required")
	}
	if strings.ContainsRune(name, '\x00') || strings.TrimSpace(name) == "" || filepath.IsAbs(name) || !filepath.IsLocal(name) {
		return "", fmt.Errorf("cron script must be a workspace-relative file under .ttgide/cron-scripts")
	}
	ext := strings.ToLower(filepath.Ext(name))
	if ext != ".py" && ext != ".sh" && ext != ".bash" {
		return "", fmt.Errorf("cron scripts must use .py, .sh, or .bash")
	}
	root, err := filepath.Abs(workspace)
	if err != nil {
		return "", err
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve cron workspace: %w", err)
	}
	stateDir := filepath.Join(resolvedRoot, ".ttgide")
	if err := ensureCronScriptDir(resolvedRoot, stateDir); err != nil {
		return "", err
	}
	scriptDir := filepath.Join(stateDir, "cron-scripts")
	if err := ensureCronScriptDir(resolvedRoot, scriptDir); err != nil {
		return "", err
	}
	resolvedDir, err := filepath.EvalSymlinks(scriptDir)
	if err != nil {
		return "", err
	}
	if !withinDirectory(resolvedRoot, resolvedDir) {
		return "", fmt.Errorf("cron script directory resolves outside the workspace")
	}
	candidate := filepath.Join(resolvedDir, filepath.Clean(name))
	resolvedScript, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("cron script %q not found under .ttgide/cron-scripts: %w", name, err)
	}
	if !withinDirectory(resolvedDir, resolvedScript) {
		return "", fmt.Errorf("cron script resolves outside .ttgide/cron-scripts")
	}
	info, err := os.Stat(resolvedScript)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("cron script must be a regular file")
	}
	if info.Size() > 1<<20 {
		return "", fmt.Errorf("cron script exceeds the 1 MiB size limit")
	}
	return resolvedScript, nil
}

// [ensureCronScriptDir] Tác dụng: Đảm bảo khởi tạo sẵn sàng cho lịch hẹn tự động (Cron) script dir | Gọi tới: os.Lstat, os.IsNotExist, os.Mkdir, os.IsExist, info.Mode, info.IsDir, filepath.EvalSymlinks, withinDirectory.
func ensureCronScriptDir(workspaceRoot, path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
			return err
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("cron script directory must be a real directory inside the workspace")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if !withinDirectory(workspaceRoot, resolved) {
		return fmt.Errorf("cron script directory resolves outside the workspace")
	}
	return nil
}

// [RunCronScript] Tác dụng: Chạy luồng xử lý lịch hẹn tự động (Cron) script | Gọi tới: context.Background, ResolveCronScript, filepath.Ext, exec.LookPath, context.WithTimeout, cancel, exec.CommandContext, configureCronScriptCommand, filepath.Dir, cronScriptEnvironment, capabilities.HideWindow, cmd.Start, attachCronScriptProcess, Kill, cmd.Wait, closeTree.Do, closeProcessTree, processDone.Store, stdout.String, stdout.Truncated, stderr.Truncated, runCtx.Err.
var ErrCronScriptUnknownOutcome = errors.New("UNKNOWN_OUTCOME: cron script started; reconcile effects before retry")

func RunCronScript(ctx context.Context, workspace, name string) (output string, returnErr error) {
	unlock, lockErr := capabilities.LockWorkspaceExecution(workspace)
	if lockErr != nil {
		return "", lockErr
	}
	defer unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	path, err := ResolveCronScript(workspace, name)
	if err != nil {
		return "", err
	}
	var argv []string
	switch strings.ToLower(filepath.Ext(path)) {
	case ".py":
		python, err := pythonCommand("", exec.LookPath)
		if err != nil {
			return "", err
		}
		interpreter, err := exec.LookPath(python)
		if err != nil {
			return "", fmt.Errorf("Python interpreter %q is not installed", python)
		}
		argv = []string{interpreter, path}
	case ".sh", ".bash":
		bash, err := exec.LookPath("bash")
		if err != nil {
			return "", fmt.Errorf("bash is required to run this cron script")
		}
		argv = []string{bash, path}
	}
	runCtx, cancel := context.WithTimeout(ctx, cronScriptTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...)
	configureCronScriptCommand(cmd)
	cmd.Dir = filepath.Dir(path)
	cmd.Env = cronScriptEnvironment()
	stdout, stderr := &cronOutput{}, &cronOutput{}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	capabilities.HideWindow(cmd)
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start cron script: %w", err)
	}
	defer func() {
		if returnErr != nil {
			returnErr = fmt.Errorf("%w: %w", ErrCronScriptUnknownOutcome, returnErr)
		}
	}()
	processTree, err := attachCronScriptProcess(cmd)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return "", fmt.Errorf("contain cron script process: %w", err)
	}
	var closeTree sync.Once
	closeProcessTree := func() { closeTree.Do(func() { _ = processTree.Close() }) }
	defer closeProcessTree()
	runDone := make(chan struct{})
	watcherDone := make(chan struct{})
	processDone := atomic.Bool{}
	go func() {
		defer close(watcherDone)
		select {
		case <-runCtx.Done():
			if !processDone.Load() {
				terminateCronScriptProcessTree(cmd)
				closeProcessTree()
			}
		case <-runDone:
		}
	}()
	runErr := cmd.Wait()
	if cmd.ProcessState != nil {
		exit := cmd.ProcessState.ExitCode()
		capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{Process: &capabilities.ProcessEvidence{TaskID: fmt.Sprintf("cron_process_%d", cmd.Process.Pid), Done: true, Canceled: runCtx.Err() != nil, ExitCode: &exit}})
	}
	processDone.Store(true)
	close(runDone)
	<-watcherDone
	if runCtx.Err() != nil && runErr == nil {
		return stdout.String(), runCtx.Err()
	}
	if runErr != nil {
		stdoutText := stdout.String()
		stderrText := strings.TrimSpace(stderr.String())
		if stdout.Truncated() {
			stdoutText += "\n[script stdout truncated at 1 MiB]"
		}
		if stderr.Truncated() {
			stderrText += "\n[script stderr truncated at 1 MiB]"
		}
		if runCtx.Err() == context.DeadlineExceeded {
			return stdoutText, fmt.Errorf("cron script timed out after %s", cronScriptTimeout)
		}
		if stderrText != "" {
			return stdoutText, fmt.Errorf("cron script failed: %s", stderrText)
		}
		return stdoutText, fmt.Errorf("cron script failed: %w", runErr)
	}
	result := strings.TrimSpace(stdout.String())
	if stdout.Truncated() {
		result += "\n[script output truncated at 1 MiB]"
	}
	return result, nil
}

// [cronOutput] Cấu trúc dữ liệu (struct) biểu diễn lịch hẹn tự động (Cron) output (internal/capabilities/tools/terminal/schedule.go).
type cronOutput struct {
	bytes.Buffer
	truncated bool
}

// [cronOutput.Write] Tác dụng: Ghi dữ liệu write | Gọi tới: b.Len, Write.
func (b *cronOutput) Write(p []byte) (int, error) {
	remaining := cronScriptOutputLimit - b.Len()
	if remaining <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > remaining {
		b.truncated = true
		_, _ = b.Buffer.Write(p[:remaining])
		return len(p), nil
	}
	return b.Buffer.Write(p)
}

// [cronOutput.Truncated] Tác dụng: Xử lý nghiệp vụ truncated | Tệp: internal/capabilities/tools/terminal/schedule.go.
func (b *cronOutput) Truncated() bool { return b.truncated }

// [cronScriptEnvironment] Tác dụng: Xử lý nghiệp vụ lịch hẹn tự động (Cron) script environment | Gọi tới: os.Environ.
func cronScriptEnvironment() []string {
	allowed := map[string]bool{"PATH": true, "SYSTEMROOT": true, "WINDIR": true, "TEMP": true, "TMP": true, "LANG": true, "LC_ALL": true}
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if allowed[strings.ToUpper(key)] {
			env = append(env, entry)
		}
	}
	return env
}

// [withinDirectory] Tác dụng: Xử lý nghiệp vụ within directory | Gọi tới: filepath.Rel, filepath.IsAbs.
func withinDirectory(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

var _ io.Writer = (*cronOutput)(nil)
