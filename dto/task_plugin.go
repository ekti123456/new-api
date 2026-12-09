package dto

type TaskView struct {
	CreatedAt  int64  `json:"created_at"`
	Data       any    `json:"data,omitempty"`
	FailReason string `json:"fail_reason"`
	FinishedAt int64  `json:"finished_at,omitempty"`
	Platform   string `json:"platform"`
	Progress   string `json:"progress"`
	Status     string `json:"status"`
	TaskID     string `json:"task_id"`
	UpdatedAt  int64  `json:"updated_at,omitempty"`
}

type TaskPluginError struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	HTTPStatus int    `json:"httpStatus"`
	Retryable  bool   `json:"retryable"`
}
