// Package tools provides a thin re-export layer that collects all agent tools
// from their individual sub-packages.
//
// Each tool lives in its own sub-package (exec, files, skills, web) so that
// tool-specific helpers can coexist without polluting a shared namespace.
package tools

import (
	"context"
	"io"

	"github.com/q15co/q15/systems/agent/internal/agent"
	"github.com/q15co/q15/systems/agent/internal/decision"
	"github.com/q15co/q15/systems/agent/internal/embed"
	"github.com/q15co/q15/systems/agent/internal/execution"
	"github.com/q15co/q15/systems/agent/internal/fileops"
	q15media "github.com/q15co/q15/systems/agent/internal/media"
	"github.com/q15co/q15/systems/agent/internal/modelcatalog"
	scheduled "github.com/q15co/q15/systems/agent/internal/schedule"

	"github.com/q15co/q15/systems/agent/internal/selectionstore"
	decisiontools "github.com/q15co/q15/systems/agent/internal/tools/decision"
	embedtools "github.com/q15co/q15/systems/agent/internal/tools/embed"
	"github.com/q15co/q15/systems/agent/internal/tools/exec"
	"github.com/q15co/q15/systems/agent/internal/tools/files"
	mediatools "github.com/q15co/q15/systems/agent/internal/tools/media"
	modeltools "github.com/q15co/q15/systems/agent/internal/tools/models"
	scheduletools "github.com/q15co/q15/systems/agent/internal/tools/schedule"
	"github.com/q15co/q15/systems/agent/internal/tools/skills"
	"github.com/q15co/q15/systems/agent/internal/tools/subagent"
	"github.com/q15co/q15/systems/agent/internal/tools/web"
)

// NewDecisionCheck delegates to decision.NewCheck.
func NewDecisionCheck(client decision.Client) *decisiontools.Check {
	return decisiontools.NewCheck(client)
}

// FileToolExecutor performs rooted file operations inside the runtime-visible roots.
type FileToolExecutor = files.FileToolExecutor

// NewReadFile delegates to files.NewReadFile.
func NewReadFile(exec FileToolExecutor) *files.ReadFile {
	return files.NewReadFile(exec)
}

// NewWriteFile delegates to files.NewWriteFile.
func NewWriteFile(exec FileToolExecutor) *files.WriteFile {
	return files.NewWriteFile(exec)
}

// NewEditFile delegates to files.NewEditFile.
func NewEditFile(exec FileToolExecutor) *files.EditFile {
	return files.NewEditFile(exec)
}

// NewApplyPatch delegates to files.NewApplyPatch.
func NewApplyPatch(exec FileToolExecutor) *files.ApplyPatch {
	return files.NewApplyPatch(exec)
}

// ExecRuntimeInfo contains the capabilities reported by the execution service.
type ExecRuntimeInfo = exec.RuntimeInfo

// NewExec delegates to exec.NewExec.
func NewExec(client execution.Service, runtime ExecRuntimeInfo) *exec.Exec {
	return exec.NewExec(client, runtime)
}

// NewExecList delegates to exec.NewList.
func NewExecList(client execution.Service) *exec.List {
	return exec.NewList(client)
}

// NewExecRead delegates to exec.NewRead.
func NewExecRead(client execution.Service) *exec.Read {
	return exec.NewRead(client)
}

// NewExecWrite delegates to exec.NewWrite.
func NewExecWrite(client execution.Service) *exec.Write {
	return exec.NewWrite(client)
}

// NewExecKill delegates to exec.NewKill.
func NewExecKill(client execution.Service) *exec.Kill {
	return exec.NewKill(client)
}

// NewLoadImage delegates to media.NewLoadImage.
func NewLoadImage(paths fileops.Settings, mediaStore q15media.Store) *mediatools.LoadImage {
	return mediatools.NewLoadImage(paths, mediaStore)
}

// NewAttachMedia delegates to media.NewAttachMedia.
func NewAttachMedia(paths fileops.Settings, mediaStore q15media.Store) *mediatools.AttachMedia {
	return mediatools.NewAttachMedia(paths, mediaStore)
}

// NewValidateSkill delegates to skills.NewValidateSkill.
func NewValidateSkill(validator skills.SkillValidator) *skills.ValidateSkill {
	return skills.NewValidateSkill(validator)
}

// NewListProviders delegates to models.NewListProviders.
func NewListProviders(
	registry *modelcatalog.Registry,
	selection *modelcatalog.Selection,
) *modeltools.ListProviders {
	return modeltools.NewListProviders(registry, selection)
}

// NewListModels delegates to models.NewListModels.
func NewListModels(
	registry *modelcatalog.Registry,
	selection *modelcatalog.Selection,
) *modeltools.ListModels {
	return modeltools.NewListModels(registry, selection)
}

// NewSwitchModel delegates to models.NewSwitchModel.
func NewSwitchModel(
	registry *modelcatalog.Registry,
	selection *modelcatalog.Selection,
	store *selectionstore.Store,
) *modeltools.SwitchModel {
	return modeltools.NewSwitchModel(registry, selection, store)
}

// NewWebFetch delegates to web.NewFetch.
func NewWebFetch() *web.Fetch {
	return web.NewFetch()
}

// SearchProvider is one web search backend (Brave, Ollama, ...).
type SearchProvider = web.Provider

// WebSearchConfig is the resolved web_search configuration: one field per
// supported provider, empty when that provider is not configured.
type WebSearchConfig = web.SearchConfig

// NewSearchProviders delegates to web.NewProviders.
func NewSearchProviders(cfg WebSearchConfig) ([]SearchProvider, error) {
	return web.NewProviders(cfg)
}

// NewWebSearch delegates to web.NewSearch.
func NewWebSearch(providers []SearchProvider) (*web.Search, error) {
	return web.NewSearch(providers)
}

// NewBraveWebSearch builds the Brave-backed web search provider used when a
// Brave API key is configured.
func NewBraveWebSearch(apiKey string) (*web.BraveWebSearch, error) {
	return web.NewBraveWebSearch(apiKey)
}

// NewEmbedSources delegates to embedtools.NewSources.
func NewEmbedSources(service *embed.Service) *embedtools.Sources {
	return embedtools.NewSources(service)
}

// NewEmbedSync delegates to embedtools.NewSync.
func NewEmbedSync(jobs *embed.SyncJobManager) *embedtools.Sync {
	return embedtools.NewSync(jobs)
}

// NewEmbedSearch delegates to embedtools.NewSearch.
func NewEmbedSearch(service *embed.Service) *embedtools.Search {
	return embedtools.NewSearch(service)
}

// NewEmbedStatus delegates to embedtools.NewStatus.
func NewEmbedStatus(service *embed.Service) *embedtools.Status {
	return embedtools.NewStatus(service)
}

// NewEmbedJob delegates to embedtools.NewJob.
func NewEmbedJob(jobs *embed.SyncJobManager) *embedtools.Job {
	return embedtools.NewJob(jobs)
}

// NewScheduleCreate delegates to schedule.NewCreate.
func NewScheduleCreate(manager *scheduled.Manager) *scheduletools.Create {
	return scheduletools.NewCreate(manager)
}

// NewScheduleList delegates to schedule.NewList.
func NewScheduleList(manager *scheduled.Manager) *scheduletools.List {
	return scheduletools.NewList(manager)
}

// NewScheduleRuns delegates to schedule.NewRuns.
func NewScheduleRuns(manager *scheduled.Manager) *scheduletools.Runs {
	return scheduletools.NewRuns(manager)
}

// NewScheduleUpdate delegates to schedule.NewUpdate.
func NewScheduleUpdate(manager *scheduled.Manager) *scheduletools.Update {
	return scheduletools.NewUpdate(manager)
}

// NewScheduleDelete delegates to schedule.NewDelete.
func NewScheduleDelete(manager *scheduled.Manager) *scheduletools.Delete {
	return scheduletools.NewDelete(manager)
}

// NewSubAgentManager constructs a delegated sub-agent session manager. ctx is
// the application root context the manager derives session lifetimes from.
func NewSubAgentManager(
	ctx context.Context,
	registry *modelcatalog.Registry,
	factory subagent.ModelFactory,
	baseTools agent.ToolRegistry,
	mediaStore q15media.Store,
	skillResolver subagent.SkillResolver,
	dumpWriter io.Writer,
	contextFitter agent.RequestContextFitter,
	publisher subagent.CompletionPublisher,
) *subagent.Manager {
	return subagent.NewManager(
		ctx,
		registry,
		factory,
		baseTools,
		mediaStore,
		skillResolver,
		dumpWriter,
		contextFitter,
		publisher,
	)
}
