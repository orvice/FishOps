package mcpserver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/orvice/FishOps/internal/k8s"
)

const (
	listJobTemplatesToolName = "k8s_list_job_templates"
	runJobToolName           = "k8s_run_job"
	getJobRunToolName        = "k8s_get_job_run"
)

// registerKubernetesJobTools adds the tools that run administrator-approved Jobs.
// Templates themselves are managed only in the console.
func (t *tools) registerKubernetesJobTools(srv *mcp.Server) {
	addServiceAuditedTool(srv, &mcp.Tool{
		Name: listJobTemplatesToolName,
		Description: "List the Job templates this token may run in a cluster. An administrator approves each template and grants it to " +
			"tokens one by one; read, write and exec permissions do not include any. A template fixes the namespace, image, command, " +
			"arguments and service account, and none of them can be overridden.",
	}, t.listK8sJobTemplates)

	addServiceAuditedTool(srv, &mcp.Tool{
		Name: runJobToolName,
		Description: "Create a one-shot Job from an approved template. cluster_id and namespace must match the template. " +
			"idempotency_key is REQUIRED unless dry_run is set: choose a new one for each intended run and send the same one when " +
			"retrying, and at most one Job is created. replayed=true means this call created nothing because the key already has a Job. " +
			"If the outcome is reported as unknown the Job may exist: never switch to a new key, retry with the same one or look up the run_id in the error. " +
			"Set dry_run to have the API server validate the Job without creating it. " +
			"A failed Job is never retried automatically. The call returns once the Job is accepted; follow it with " + getJobRunToolName + ".",
	}, t.runK8sJob)

	addServiceAuditedTool(srv, &mcp.Tool{
		Name: getJobRunToolName,
		Description: "Get a run's current state and its pods with their exit codes. state is pending, running, succeeded or failed; " +
			"unconfirmed means the cluster never confirmed the Job, and gone means it was removed, which happens 72 hours after it finishes. " +
			"Read a pod's output with " + getPodLogsToolName + ".",
	}, t.getK8sJobRun)
}

type listK8sJobTemplatesInput struct {
	ClusterID string `json:"cluster_id" jsonschema:"the kubernetes cluster id; required"`
}

type k8sJobTemplateOutput struct {
	ID                 string   `json:"id"`
	Name               string   `json:"name"`
	Description        string   `json:"description,omitempty"`
	ClusterID          string   `json:"cluster_id"`
	Namespace          string   `json:"namespace"`
	Image              string   `json:"image"`
	Command            []string `json:"command"`
	Args               []string `json:"args,omitempty"`
	ServiceAccountName string   `json:"service_account_name,omitempty"`
	TimeoutSeconds     int64    `json:"timeout_seconds"`
}

type listK8sJobTemplatesOutput struct {
	Templates []k8sJobTemplateOutput `json:"templates"`
}

func (t *tools) listK8sJobTemplates(ctx context.Context, _ *mcp.CallToolRequest, in listK8sJobTemplatesInput) (*mcp.CallToolResult, listK8sJobTemplatesOutput, error) {
	templates, err := t.kubernetes.ListJobTemplates(ctx, mcpK8sPrincipal(ctx), in.ClusterID)
	if err != nil {
		return nil, listK8sJobTemplatesOutput{}, mapK8sError(err)
	}
	out := listK8sJobTemplatesOutput{Templates: make([]k8sJobTemplateOutput, 0, len(templates))}
	for _, template := range templates {
		out.Templates = append(out.Templates, k8sJobTemplateOutput{
			ID:                 template.ID,
			Name:               template.Name,
			Description:        template.Description,
			ClusterID:          template.ClusterID,
			Namespace:          template.Namespace,
			Image:              template.Image,
			Command:            template.Command,
			Args:               template.Args,
			ServiceAccountName: template.ServiceAccountName,
			TimeoutSeconds:     template.TimeoutSeconds,
		})
	}
	return nil, out, nil
}

type runK8sJobInput struct {
	ClusterID      string `json:"cluster_id" jsonschema:"the kubernetes cluster id; must match the template"`
	Namespace      string `json:"namespace" jsonschema:"the namespace; must match the template"`
	TemplateID     string `json:"template_id" jsonschema:"the approved template to run"`
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"identifies this run; repeat it when retrying. Required unless dry_run is set"`
	DryRun         bool   `json:"dry_run,omitempty" jsonschema:"validate the Job on the API server without creating it"`
}

type k8sJobPodOutput struct {
	Name     string `json:"name"`
	Phase    string `json:"phase,omitempty"`
	Reason   string `json:"reason,omitempty"`
	ExitCode *int32 `json:"exit_code,omitempty"`
}

type k8sJobRunOutput struct {
	RunID          string            `json:"run_id,omitempty"`
	TemplateID     string            `json:"template_id"`
	TemplateName   string            `json:"template_name"`
	ClusterID      string            `json:"cluster_id"`
	Namespace      string            `json:"namespace"`
	JobName        string            `json:"job_name,omitempty"`
	RequestedAt    string            `json:"requested_at,omitempty"`
	DryRun         bool              `json:"dry_run"`
	Replayed       bool              `json:"replayed"`
	State          string            `json:"state"`
	Reason         string            `json:"reason,omitempty"`
	Message        string            `json:"message,omitempty"`
	StartTime      string            `json:"start_time,omitempty"`
	CompletionTime string            `json:"completion_time,omitempty"`
	Pods           []k8sJobPodOutput `json:"pods,omitempty"`
}

func (t *tools) runK8sJob(ctx context.Context, _ *mcp.CallToolRequest, in runK8sJobInput) (*mcp.CallToolResult, k8sJobRunOutput, error) {
	run, err := t.kubernetes.RunJob(ctx, mcpK8sPrincipal(ctx), k8s.RunJobInput{
		ClusterID:      in.ClusterID,
		Namespace:      in.Namespace,
		TemplateID:     in.TemplateID,
		IdempotencyKey: in.IdempotencyKey,
		DryRun:         in.DryRun,
	})
	if err != nil {
		return nil, k8sJobRunOutput{}, mapK8sError(err)
	}
	return nil, jobRunToOutput(run), nil
}

type getK8sJobRunInput struct {
	ClusterID string `json:"cluster_id" jsonschema:"the kubernetes cluster id; required"`
	RunID     string `json:"run_id" jsonschema:"the run_id returned by k8s_run_job"`
}

func (t *tools) getK8sJobRun(ctx context.Context, _ *mcp.CallToolRequest, in getK8sJobRunInput) (*mcp.CallToolResult, k8sJobRunOutput, error) {
	run, err := t.kubernetes.GetJobRun(ctx, mcpK8sPrincipal(ctx), in.ClusterID, in.RunID)
	if err != nil {
		return nil, k8sJobRunOutput{}, mapK8sError(err)
	}
	return nil, jobRunToOutput(run), nil
}

func jobRunToOutput(run k8s.JobRun) k8sJobRunOutput {
	template := run.Run.Template
	out := k8sJobRunOutput{
		RunID:          run.Run.ID,
		TemplateID:     template.ID,
		TemplateName:   template.Name,
		ClusterID:      template.ClusterID,
		Namespace:      template.Namespace,
		JobName:        run.Run.JobName,
		RequestedAt:    formatTime(run.Run.CreatedAt),
		DryRun:         run.DryRun,
		Replayed:       run.Replayed,
		State:          run.State,
		Reason:         run.Reason,
		Message:        run.Message,
		StartTime:      formatTimePtr(run.StartTime),
		CompletionTime: formatTimePtr(run.CompletionTime),
	}
	if run.DryRun {
		out.State = "preflight_passed"
	}
	for _, pod := range run.Pods {
		out.Pods = append(out.Pods, k8sJobPodOutput(pod))
	}
	return out
}
