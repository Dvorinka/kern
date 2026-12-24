package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// APIError is a non-2xx GitHub response. Status lets callers distinguish
// missing permissions (403) from transient failures without parsing strings.
type APIError struct {
	Method string
	Path   string
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("github %s %s: %d %s", e.Method, e.Path, e.Status, e.Body)
}

// StatusCode returns the HTTP status of a GitHub API error, or 0.
func StatusCode(err error) int {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status
	}
	return 0
}

// DeploymentRequest is the POST /deployments payload. RequiredContexts is
// always sent as an empty array so GitHub creates the deployment without
// gating on commit statuses; workflow conditions are KERN's own gate.
type DeploymentRequest struct {
	Ref                   string   `json:"ref"`
	Environment           string   `json:"environment"`
	Description           string   `json:"description,omitempty"`
	RequiredContexts      []string `json:"required_contexts"`
	AutoMerge             *bool    `json:"auto_merge,omitempty"`
	TransientEnvironment  bool     `json:"transient_environment,omitempty"`
	ProductionEnvironment bool     `json:"production_environment,omitempty"`
	Task                  string   `json:"task,omitempty"`
}

// DeploymentStatusRequest is the POST /deployments/{id}/statuses payload.
type DeploymentStatusRequest struct {
	State          string `json:"state"`
	LogURL         string `json:"log_url,omitempty"`
	Description    string `json:"description,omitempty"`
	EnvironmentURL string `json:"environment_url,omitempty"`
	AutoInactive   *bool  `json:"auto_inactive,omitempty"`
}

// CreateDeployment creates a GitHub Deployment and returns its id.
func (c *Client) CreateDeployment(ctx context.Context, repo string, in DeploymentRequest) (int64, error) {
	if in.RequiredContexts == nil {
		in.RequiredContexts = []string{}
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := c.do(ctx, http.MethodPost, "/repos/"+repo+"/deployments", "", in, &out); err != nil {
		return 0, err
	}
	return out.ID, nil
}

// CreateDeploymentStatus posts one status transition for a deployment.
func (c *Client) CreateDeploymentStatus(ctx context.Context, repo string, deploymentID int64, in DeploymentStatusRequest) error {
	return c.do(ctx, http.MethodPost,
		fmt.Sprintf("/repos/%s/deployments/%d/statuses", repo, deploymentID), "", in, nil)
}
