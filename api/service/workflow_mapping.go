package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
)

const (
	windowsWorkflowFilename = "rustqs-windows.yml"
	linuxWorkflowFilename   = "rustqs-linux.yml"
	androidWorkflowFilename = "rustqs-android.yml"
	// workflowIdentityGuardMarker is the exact compatibility marker required
	// in the provider-owned workflow content at the resolved immutable SHA.
	workflowIdentityGuardMarker = "# deskforge-workflow-identity-guard: v1"
)

// workflowExecutionRef accepts only a fully qualified workflow-tag selector.
// Callers apply RequireWorkflowRefApproval before catalog or build operations;
// empty and historical branch selectors are never converted to a moving ref.
func workflowExecutionRef(config *model.GithubBuildConfig) (string, error) {
	if config == nil {
		return "", errors.New("GitHub build config is missing")
	}
	ref := config.Branch
	if ref == "" {
		return "", &WorkflowRefApprovalError{Reason: "no workflow tag has been selected"}
	}
	if ref != strings.TrimSpace(ref) {
		return "", &WorkflowRefApprovalError{Reason: "workflow tag selector is malformed"}
	}
	return approvedWorkflowRef(ref)
}

// WorkflowRefApprovalError means the explicit approval of a verified workflow
// tag required before catalog access or a build is missing or invalid. Reason
// is internal and must not be returned directly by HTTP controllers.
type WorkflowRefApprovalError struct {
	Reason string
}

func (e *WorkflowRefApprovalError) Error() string {
	if e == nil || e.Reason == "" {
		return "workflow reference approval is required"
	}
	return "workflow reference approval is required: " + e.Reason
}

// approvedWorkflowRef validates the deliberately closed operator approval
// domain. Only a provider-derived fully-qualified tag selector is acceptable.
func approvedWorkflowRef(selector string) (string, error) {
	if !strings.HasPrefix(selector, "refs/tags/") || validGithubSourceSHA(selector) || !validGithubWorkflowRef(selector) {
		return "", &WorkflowRefApprovalError{Reason: "selector is outside the approved workflow reference domain"}
	}
	if validGithubSourceSHA(strings.TrimPrefix(selector, "refs/tags/")) {
		return "", &WorkflowRefApprovalError{Reason: "raw SHA selectors are not approved"}
	}
	return selector, nil
}

// RequireWorkflowRefApproval is the shared gate for provider-backed catalog
// reads and builds. It validates the repository, selector, and persisted
// approval; missing credentials are surfaced before a missing approval only
// when no approved workflow tag is available.
func (s *GithubBuildConfigService) RequireWorkflowRefApproval(config *model.GithubBuildConfig) error {
	if config == nil {
		return &WorkflowRefApprovalError{Reason: "configured selector is invalid"}
	}
	if strings.TrimSpace(config.Repo) == "" {
		return &GithubBuildRepositoryNotConfiguredError{}
	}
	if err := validateGithubRepo(config.Repo); err != nil {
		return err
	}
	ref, err := workflowExecutionRef(config)
	if err != nil {
		return workflowApprovalSetupError(config, "configured selector is invalid")
	}
	if !config.WorkflowRefApproved || !config.WorkflowRefProviderVerified || !validGithubSourceSHA(config.WorkflowRefApprovalSHA) {
		return workflowApprovalSetupError(config, fmt.Sprintf("selector %q has not been approved", ref))
	}
	if _, err := approvedWorkflowRef(ref); err != nil {
		return workflowApprovalSetupError(config, err.Error())
	}
	return nil
}

func workflowApprovalSetupError(config *model.GithubBuildConfig, reason string) error {
	if config != nil && config.Token == "" {
		return &GithubBuildPATNotConfiguredError{}
	}
	return &WorkflowRefApprovalError{Reason: reason}
}

// WorkflowTagOption is the safe admin-facing representation of a provider
// candidate. The tag label is the only value a client may select; refs, SHAs,
// verification objects, and credentials remain inside the provider boundary.
type WorkflowTagOption struct {
	Tag   string `json:"tag"`
	Label string `json:"label"`
}

func workflowTagLabel(value string) (string, error) {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "refs/tags/") {
		return "", &WorkflowRefApprovalError{Reason: "workflow tag must be selected by its provider-derived label"}
	}
	selector := "refs/tags/" + value
	if value == "" || !validGithubWorkflowRef(selector) || validGithubSourceSHA(value) {
		return "", &WorkflowRefApprovalError{Reason: "workflow tag is outside the provider-derived domain"}
	}
	return value, nil
}

// ApproveWorkflowTag resolves and verifies a provider-derived annotated tag,
// confirms the current owned workflow is ready at that exact commit, and then
// writes selector, SHA, and approval metadata in one repo-scoped update.
func (s *GithubBuildConfigService) ApproveWorkflowTag(tag string) (*model.GithubBuildConfig, error) {
	config, err := s.Get()
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(config.Repo) == "" {
		return nil, &GithubBuildRepositoryNotConfiguredError{}
	}
	if err := validateGithubRepo(config.Repo); err != nil {
		return nil, &WorkflowRefApprovalError{Reason: "configured repository is invalid"}
	}
	tag, err = workflowTagLabel(tag)
	if err != nil {
		return nil, err
	}
	ref := "refs/tags/" + tag
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	policyConfig := *config
	policyConfig.Branch = ref
	execution, err := s.validateWorkflowRefPolicy(ctx, &policyConfig)
	if err != nil {
		return nil, fmt.Errorf("validate workflow reference policy: %w", err)
	}
	workflow, err := WorkflowFilenameForPlatform(string(PlatformWindows))
	if err != nil {
		return nil, err
	}
	if err := s.verifyWorkflowAvailable(ctx, &policyConfig, workflow, execution.SHA); err != nil {
		return nil, fmt.Errorf("validate workflow readiness: %w", err)
	}
	if err := updateGithubBuildConfigMetadata(config.Id, config.Repo, map[string]any{
		"branch":                         ref,
		"workflow_ref_approved":          true,
		"workflow_ref_provider_verified": true,
		"workflow_ref_approval_sha":      execution.SHA,
	}); err != nil {
		return nil, err
	}
	config.Branch = ref
	config.WorkflowRefApproved = true
	config.WorkflowRefProviderVerified = true
	config.WorkflowRefApprovalSHA = execution.SHA
	return config, nil
}

// workflowDispatchTagSelector converts the approved fully-qualified tag ref to
// the short selector required by GitHub's workflow_dispatch REST contract.
// GitHub does not accept a raw commit SHA here. Production dispatch therefore
// remains tag-only: the caller must have already passed the final provider
// policy check proving a verified annotated tag is covered by active update and
// deletion protection with an empty bypass-actor list and
// current_user_can_bypass=never. Protected verified annotated tags are a
// compensating control, but they do not provide atomic SHA binding or close the
// selector/SHA race; this boundary must never silently turn a branch or SHA
// into a dispatch selector.
func workflowDispatchTagSelector(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if _, err := approvedWorkflowRef(ref); err != nil {
		return "", fmt.Errorf("workflow_dispatch requires an approved tag selector: %w", err)
	}
	return strings.TrimPrefix(ref, "refs/tags/"), nil
}

// WorkflowExecutionIdentity is the two-part identity needed by GitHub: Ref
// selects the workflow definition for dispatch, while SHA pins the commit that
// the resulting run must execute.
type WorkflowExecutionIdentity struct {
	Ref                string
	SHA                string
	VerificationReason string
	TrustStatus        string
}

type githubTagObjectRecord struct {
	SHA    string `json:"sha"`
	Object struct {
		SHA  string `json:"sha"`
		Type string `json:"type"`
	} `json:"object"`
	Verification struct {
		Verified bool   `json:"verified"`
		Reason   string `json:"reason"`
	} `json:"verification"`
}

type githubRulesetBypassActor struct {
	ActorID    *int64 `json:"actor_id"`
	ActorType  string `json:"actor_type"`
	BypassMode string `json:"bypass_mode"`
}

func (a *githubRulesetBypassActor) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	var raw struct {
		ActorID    json.RawMessage `json:"actor_id"`
		ActorType  string          `json:"actor_type"`
		BypassMode string          `json:"bypass_mode"`
	}
	if err := decoder.Decode(&raw); err != nil {
		return err
	}
	if raw.ActorID == nil {
		return errors.New("ruleset bypass actor is missing actor_id")
	}
	if string(raw.ActorID) != "null" {
		var actorID int64
		if err := json.Unmarshal(raw.ActorID, &actorID); err != nil {
			return fmt.Errorf("decode actor_id: %w", err)
		}
		a.ActorID = &actorID
	} else {
		a.ActorID = nil
	}
	if raw.ActorType == "" {
		return errors.New("ruleset bypass actor is missing actor_type")
	}
	switch raw.ActorType {
	case "Integration", "OrganizationAdmin", "RepositoryRole", "Team", "DeployKey", "User":
	default:
		return fmt.Errorf("unsupported ruleset bypass actor type %q", raw.ActorType)
	}
	switch raw.BypassMode {
	case "always", "pull_request", "exempt":
	default:
		return fmt.Errorf("unsupported ruleset bypass mode %q", raw.BypassMode)
	}
	a.ActorType = raw.ActorType
	a.BypassMode = raw.BypassMode
	return nil
}

type githubRulesetRefNameCondition struct {
	Include []string `json:"include"`
	Exclude []string `json:"exclude"`
}

func decodeStrictGithubRulesetCondition(data []byte, conditionName string) ([]string, []string, error) {
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	var raw struct {
		Include json.RawMessage `json:"include"`
		Exclude json.RawMessage `json:"exclude"`
	}
	if err := decoder.Decode(&raw); err != nil {
		return nil, nil, err
	}
	decodePatterns := func(data json.RawMessage, field string) ([]string, error) {
		if len(data) == 0 {
			return nil, nil
		}
		if string(data) == "null" {
			return nil, fmt.Errorf("%s.%s must be an array", conditionName, field)
		}
		var patterns []string
		if err := json.Unmarshal(data, &patterns); err != nil {
			return nil, fmt.Errorf("decode %s.%s: %w", conditionName, field, err)
		}
		return patterns, nil
	}
	include, err := decodePatterns(raw.Include, "include")
	if err != nil {
		return nil, nil, err
	}
	exclude, err := decodePatterns(raw.Exclude, "exclude")
	if err != nil {
		return nil, nil, err
	}
	return include, exclude, nil
}

func (c *githubRulesetRefNameCondition) UnmarshalJSON(data []byte) error {
	include, exclude, err := decodeStrictGithubRulesetCondition(data, "ref_name")
	if err != nil {
		return err
	}
	c.Include = include
	c.Exclude = exclude
	return nil
}

type githubRulesetRuleParameters struct {
	Name     string `json:"name"`
	Negate   bool   `json:"negate"`
	Operator string `json:"operator"`
	Pattern  string `json:"pattern"`
}

type githubRulesetConditions struct {
	RefName *githubRulesetRefNameCondition `json:"ref_name"`
}

func (c *githubRulesetConditions) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	var raw struct {
		RefName json.RawMessage `json:"ref_name"`
	}
	if err := decoder.Decode(&raw); err != nil {
		return err
	}
	c.RefName = nil
	if len(raw.RefName) != 0 {
		if string(raw.RefName) == "null" {
			return errors.New("conditions.ref_name must be an object")
		}
		var refName githubRulesetRefNameCondition
		if err := json.Unmarshal(raw.RefName, &refName); err != nil {
			return fmt.Errorf("decode conditions.ref_name: %w", err)
		}
		c.RefName = &refName
	}
	return nil
}

type githubRulesetRule struct {
	Type                      string                       `json:"type"`
	Parameters                *githubRulesetRuleParameters `json:"parameters"`
	ParametersPresent         bool                         `json:"-"`
	UpdateAllowsFetchAndMerge *bool                        `json:"-"`
}

type githubRulesetUpdateParameters struct {
	UpdateAllowsFetchAndMerge *bool `json:"update_allows_fetch_and_merge"`
}

type githubRulesetRequiredDeploymentsParameters struct {
	RequiredDeploymentEnvironments *[]string `json:"required_deployment_environments"`
}

type githubRulesetWorkflowParameter struct {
	Path         *string `json:"path"`
	Ref          *string `json:"ref"`
	RepositoryID *int64  `json:"repository_id"`
	SHA          *string `json:"sha"`
}

type githubRulesetWorkflowsParameters struct {
	DoNotEnforceOnCreate *bool                             `json:"do_not_enforce_on_create"`
	Workflows            *[]githubRulesetWorkflowParameter `json:"workflows"`
}

type githubRulesetStatusCheck struct {
	Context       *string `json:"context"`
	IntegrationID *int64  `json:"integration_id"`
}

type githubRulesetRequiredStatusChecksParameters struct {
	DoNotEnforceOnCreate             *bool                       `json:"do_not_enforce_on_create"`
	RequiredStatusChecks             *[]githubRulesetStatusCheck `json:"required_status_checks"`
	StrictRequiredStatusChecksPolicy *bool                       `json:"strict_required_status_checks_policy"`
}

type githubRulesetDismissalActor struct {
	ID   *int64  `json:"id"`
	Type *string `json:"type"`
}

type githubRulesetDismissalRestriction struct {
	AllowedActors *[]githubRulesetDismissalActor `json:"allowed_actors"`
	Enabled       *bool                          `json:"enabled"`
}

type githubRulesetRequiredReviewer struct {
	FilePatterns     *[]string `json:"file_patterns"`
	MinimumApprovals *int      `json:"minimum_approvals"`
	Reviewer         *struct {
		ID   *int64  `json:"id"`
		Type *string `json:"type"`
	} `json:"reviewer"`
}

type githubRulesetPullRequestParameters struct {
	AllowedMergeMethods            *[]string                          `json:"allowed_merge_methods"`
	DismissStaleReviewsOnPush      *bool                              `json:"dismiss_stale_reviews_on_push"`
	DismissalRestriction           *githubRulesetDismissalRestriction `json:"dismissal_restriction"`
	RequireCodeOwnerReview         *bool                              `json:"require_code_owner_review"`
	RequireLastPushApproval        *bool                              `json:"require_last_push_approval"`
	RequiredApprovingReviewCount   *int                               `json:"required_approving_review_count"`
	RequiredReviewThreadResolution *bool                              `json:"required_review_thread_resolution"`
	RequiredReviewers              *[]githubRulesetRequiredReviewer   `json:"required_reviewers"`
}

type githubRulesetMergeQueueParameters struct {
	CheckResponseTimeoutMinutes  *int    `json:"check_response_timeout_minutes"`
	GroupingStrategy             *string `json:"grouping_strategy"`
	MaxEntriesToBuild            *int    `json:"max_entries_to_build"`
	MaxEntriesToMerge            *int    `json:"max_entries_to_merge"`
	MergeMethod                  *string `json:"merge_method"`
	MinEntriesToMerge            *int    `json:"min_entries_to_merge"`
	MinEntriesToMergeWaitMinutes *int    `json:"min_entries_to_merge_wait_minutes"`
}

type githubRulesetCopilotCodeReviewParameters struct {
	ReviewDraftPullRequests *bool `json:"review_draft_pull_requests"`
	ReviewOnPush            *bool `json:"review_on_push"`
}

type githubRulesetCodeScanningTool struct {
	AlertsThreshold         *string `json:"alerts_threshold"`
	SecurityAlertsThreshold *string `json:"security_alerts_threshold"`
	Tool                    *string `json:"tool"`
}

type githubRulesetCodeScanningParameters struct {
	CodeScanningTools *[]githubRulesetCodeScanningTool `json:"code_scanning_tools"`
}

type githubRulesetFilePathRestrictionParameters struct {
	RestrictedFilePaths *[]string `json:"restricted_file_paths"`
}

type githubRulesetMaxFilePathLengthParameters struct {
	MaxFilePathLength *int `json:"max_file_path_length"`
}

type githubRulesetFileExtensionRestrictionParameters struct {
	RestrictedFileExtensions *[]string `json:"restricted_file_extensions"`
}

type githubRulesetMaxFileSizeParameters struct {
	MaxFileSize *int `json:"max_file_size"`
}

func decodeStrictGithubRulesetParameters(data json.RawMessage, ruleType string, target any) error {
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode %s parameters: %w", ruleType, err)
	}
	return nil
}

func validateNonEmptyStrings(values []string, field string) error {
	if len(values) == 0 {
		return fmt.Errorf("%s must not be empty", field)
	}
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s contains an empty value", field)
		}
	}
	return nil
}

func validateGithubRulesetParameters(ruleType string, data json.RawMessage) error {
	switch ruleType {
	case "required_deployments":
		var parameters githubRulesetRequiredDeploymentsParameters
		if err := decodeStrictGithubRulesetParameters(data, ruleType, &parameters); err != nil {
			return err
		}
		if parameters.RequiredDeploymentEnvironments == nil {
			return errors.New("required_deployment_environments is required")
		}
		return validateNonEmptyStrings(*parameters.RequiredDeploymentEnvironments, "required_deployment_environments")
	case "pull_request":
		var parameters githubRulesetPullRequestParameters
		if err := decodeStrictGithubRulesetParameters(data, ruleType, &parameters); err != nil {
			return err
		}
		if parameters.DismissStaleReviewsOnPush == nil || parameters.RequireCodeOwnerReview == nil || parameters.RequireLastPushApproval == nil || parameters.RequiredApprovingReviewCount == nil || parameters.RequiredReviewThreadResolution == nil {
			return errors.New("pull_request parameters are missing a required field")
		}
		if parameters.AllowedMergeMethods != nil {
			if err := validateNonEmptyStrings(*parameters.AllowedMergeMethods, "allowed_merge_methods"); err != nil {
				return err
			}
			for _, method := range *parameters.AllowedMergeMethods {
				switch method {
				case "merge", "squash", "rebase":
				default:
					return fmt.Errorf("unsupported allowed merge method %q", method)
				}
			}
		}
		if restriction := parameters.DismissalRestriction; restriction != nil {
			if restriction.Enabled == nil || restriction.AllowedActors == nil {
				return errors.New("dismissal_restriction is missing a required field")
			}
			for _, actor := range *restriction.AllowedActors {
				if actor.ID == nil || *actor.ID <= 0 || actor.Type == nil {
					return errors.New("dismissal_restriction contains an invalid allowed actor")
				}
				switch *actor.Type {
				case "User", "Team", "IntegrationInstallation", "RepositoryRole":
				default:
					return fmt.Errorf("unsupported dismissal actor type %q", *actor.Type)
				}
			}
		}
		if reviewers := parameters.RequiredReviewers; reviewers != nil {
			for _, reviewer := range *reviewers {
				if reviewer.FilePatterns == nil || reviewer.MinimumApprovals == nil || reviewer.Reviewer == nil || reviewer.Reviewer.ID == nil || reviewer.Reviewer.Type == nil {
					return errors.New("required_reviewers contains a missing required field")
				}
				if err := validateNonEmptyStrings(*reviewer.FilePatterns, "required reviewer file_patterns"); err != nil {
					return err
				}
				if *reviewer.Reviewer.ID <= 0 || *reviewer.Reviewer.Type != "Team" {
					return errors.New("required_reviewers contains an invalid reviewer")
				}
			}
		}
	case "required_status_checks":
		var parameters githubRulesetRequiredStatusChecksParameters
		if err := decodeStrictGithubRulesetParameters(data, ruleType, &parameters); err != nil {
			return err
		}
		if parameters.RequiredStatusChecks == nil || parameters.StrictRequiredStatusChecksPolicy == nil {
			return errors.New("required_status_checks parameters are missing a required field")
		}
		if len(*parameters.RequiredStatusChecks) == 0 {
			return errors.New("required_status_checks must not be empty")
		}
		for _, check := range *parameters.RequiredStatusChecks {
			if check.Context == nil || strings.TrimSpace(*check.Context) == "" {
				return errors.New("required_status_checks contains an empty context")
			}
		}
	case "workflows":
		var parameters githubRulesetWorkflowsParameters
		if err := decodeStrictGithubRulesetParameters(data, ruleType, &parameters); err != nil {
			return err
		}
		if parameters.Workflows == nil || len(*parameters.Workflows) == 0 {
			return errors.New("workflows must not be empty")
		}
		for _, workflow := range *parameters.Workflows {
			if workflow.Path == nil || strings.TrimSpace(*workflow.Path) == "" || workflow.RepositoryID == nil || *workflow.RepositoryID <= 0 {
				return errors.New("workflows contains a missing required field")
			}
		}
	case "merge_queue":
		var parameters githubRulesetMergeQueueParameters
		if err := decodeStrictGithubRulesetParameters(data, ruleType, &parameters); err != nil {
			return err
		}
		if parameters.CheckResponseTimeoutMinutes == nil || parameters.GroupingStrategy == nil || parameters.MaxEntriesToBuild == nil || parameters.MaxEntriesToMerge == nil || parameters.MergeMethod == nil || parameters.MinEntriesToMerge == nil || parameters.MinEntriesToMergeWaitMinutes == nil {
			return errors.New("merge_queue parameters are missing a required field")
		}
		switch *parameters.GroupingStrategy {
		case "ALLGREEN", "HEADGREEN":
		default:
			return fmt.Errorf("unsupported merge queue grouping strategy %q", *parameters.GroupingStrategy)
		}
		switch *parameters.MergeMethod {
		case "MERGE", "SQUASH", "REBASE":
		default:
			return fmt.Errorf("unsupported merge queue merge method %q", *parameters.MergeMethod)
		}
	case "copilot_code_review":
		var parameters githubRulesetCopilotCodeReviewParameters
		if err := decodeStrictGithubRulesetParameters(data, ruleType, &parameters); err != nil {
			return err
		}
		if parameters.ReviewDraftPullRequests == nil && parameters.ReviewOnPush == nil {
			return errors.New("copilot_code_review parameters must not be empty")
		}
	case "code_scanning":
		var parameters githubRulesetCodeScanningParameters
		if err := decodeStrictGithubRulesetParameters(data, ruleType, &parameters); err != nil {
			return err
		}
		if parameters.CodeScanningTools == nil || len(*parameters.CodeScanningTools) == 0 {
			return errors.New("code_scanning_tools must not be empty")
		}
		for _, tool := range *parameters.CodeScanningTools {
			if tool.AlertsThreshold == nil || tool.SecurityAlertsThreshold == nil || tool.Tool == nil || strings.TrimSpace(*tool.Tool) == "" {
				return errors.New("code_scanning_tools contains a missing required field")
			}
			switch *tool.AlertsThreshold {
			case "none", "errors", "errors_and_warnings", "all":
			default:
				return fmt.Errorf("unsupported code scanning alerts threshold %q", *tool.AlertsThreshold)
			}
			switch *tool.SecurityAlertsThreshold {
			case "none", "critical", "high_or_higher", "medium_or_higher", "all":
			default:
				return fmt.Errorf("unsupported code scanning security alerts threshold %q", *tool.SecurityAlertsThreshold)
			}
		}
	case "file_path_restriction":
		var parameters githubRulesetFilePathRestrictionParameters
		if err := decodeStrictGithubRulesetParameters(data, ruleType, &parameters); err != nil {
			return err
		}
		if parameters.RestrictedFilePaths == nil {
			return errors.New("restricted_file_paths is required")
		}
		return validateNonEmptyStrings(*parameters.RestrictedFilePaths, "restricted_file_paths")
	case "max_file_path_length":
		var parameters githubRulesetMaxFilePathLengthParameters
		if err := decodeStrictGithubRulesetParameters(data, ruleType, &parameters); err != nil {
			return err
		}
		if parameters.MaxFilePathLength == nil {
			return errors.New("max_file_path_length is required")
		}
	case "file_extension_restriction":
		var parameters githubRulesetFileExtensionRestrictionParameters
		if err := decodeStrictGithubRulesetParameters(data, ruleType, &parameters); err != nil {
			return err
		}
		if parameters.RestrictedFileExtensions == nil {
			return errors.New("restricted_file_extensions is required")
		}
		return validateNonEmptyStrings(*parameters.RestrictedFileExtensions, "restricted_file_extensions")
	case "max_file_size":
		var parameters githubRulesetMaxFileSizeParameters
		if err := decodeStrictGithubRulesetParameters(data, ruleType, &parameters); err != nil {
			return err
		}
		if parameters.MaxFileSize == nil {
			return errors.New("max_file_size is required")
		}
	default:
		return fmt.Errorf("unsupported parameterized ruleset rule type %q", ruleType)
	}
	return nil
}

func (r *githubRulesetRule) UnmarshalJSON(data []byte) error {
	var raw struct {
		Type       string          `json:"type"`
		Parameters json.RawMessage `json:"parameters"`
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&raw); err != nil {
		return err
	}
	r.Type = raw.Type
	if !githubRulesetRuleTypeAllowed(r.Type) {
		return fmt.Errorf("unsupported or missing ruleset rule type %q", r.Type)
	}
	r.Parameters = nil
	r.UpdateAllowsFetchAndMerge = nil
	r.ParametersPresent = len(raw.Parameters) != 0
	if r.ParametersPresent && string(raw.Parameters) == "null" {
		return errors.New("ruleset rule parameters cannot be null")
	}
	if !r.ParametersPresent {
		if r.Type == "tag_name_pattern" || rulesetRuleRequiresParameters(r.Type) {
			return fmt.Errorf("ruleset rule %q requires parameters", r.Type)
		}
		return nil
	}
	var parameters githubRulesetRuleParameters
	parametersDecoder := json.NewDecoder(strings.NewReader(string(raw.Parameters)))
	parametersDecoder.DisallowUnknownFields()
	switch raw.Type {
	case "tag_name_pattern", "branch_name_pattern", "commit_author_email_pattern", "commit_message_pattern", "committer_email_pattern":
		if err := parametersDecoder.Decode(&parameters); err != nil {
			return fmt.Errorf("decode %s parameters: %w", raw.Type, err)
		}
		if !validGithubTagNamePattern(parameters.Operator, parameters.Pattern) {
			return fmt.Errorf("%s parameters contain an unsupported operator or pattern", raw.Type)
		}
	case "update":
		var updateParameters githubRulesetUpdateParameters
		if err := parametersDecoder.Decode(&updateParameters); err != nil {
			return fmt.Errorf("decode update parameters: %w", err)
		}
		if updateParameters.UpdateAllowsFetchAndMerge == nil {
			return errors.New("decode update parameters: update_allows_fetch_and_merge is required")
		}
		r.UpdateAllowsFetchAndMerge = updateParameters.UpdateAllowsFetchAndMerge
	case "creation", "deletion", "required_linear_history", "required_signatures", "non_fast_forward", "license_compliance_scanning":
		return fmt.Errorf("ruleset rule %q does not accept parameters", raw.Type)
	default:
		if err := validateGithubRulesetParameters(raw.Type, raw.Parameters); err != nil {
			return fmt.Errorf("decode %s parameters: %w", raw.Type, err)
		}
	}
	r.Parameters = &parameters
	return nil
}

// githubRulesetRuleTypeAllowed is intentionally explicit. Ruleset evaluation
// must reject a provider rule added outside this reviewed domain rather than
// silently treating it as irrelevant to tag protection.
func githubRulesetRuleTypeAllowed(ruleType string) bool {
	switch ruleType {
	case "creation", "update", "deletion", "required_linear_history", "merge_queue",
		"required_deployments", "required_signatures", "pull_request", "required_status_checks",
		"non_fast_forward", "workflows", "copilot_code_review", "code_scanning",
		"commit_author_email_pattern", "commit_message_pattern", "committer_email_pattern",
		"branch_name_pattern", "tag_name_pattern", "license_compliance_scanning",
		"file_path_restriction", "max_file_path_length", "file_extension_restriction", "max_file_size":
		return true
	default:
		return false
	}
}

func rulesetRuleRequiresParameters(ruleType string) bool {
	switch ruleType {
	case "required_deployments", "pull_request", "required_status_checks", "workflows",
		"merge_queue", "copilot_code_review", "code_scanning", "file_path_restriction",
		"max_file_path_length", "file_extension_restriction", "max_file_size",
		"commit_author_email_pattern", "commit_message_pattern", "committer_email_pattern",
		"branch_name_pattern":
		return true
	default:
		return false
	}
}

type githubRepositoryRulesetRecord struct {
	ID                   int64                       `json:"id"`
	Target               string                      `json:"target"`
	Enforcement          string                      `json:"enforcement"`
	SourceType           string                      `json:"source_type"`
	Source               string                      `json:"source"`
	BypassActors         *[]githubRulesetBypassActor `json:"bypass_actors"`
	CurrentUserCanBypass *string                     `json:"current_user_can_bypass"`
	Conditions           *githubRulesetConditions    `json:"conditions"`
	Rules                []githubRulesetRule         `json:"rules"`
}

type githubRulesetSummary struct {
	ID int64 `json:"id"`
}

type githubRepositoryRulesetDetail struct {
	ID                   *int64          `json:"id"`
	Name                 *string         `json:"name"`
	Target               *string         `json:"target"`
	Enforcement          *string         `json:"enforcement"`
	SourceType           *string         `json:"source_type"`
	Source               *string         `json:"source"`
	CreatedAt            json.RawMessage `json:"created_at"`
	UpdatedAt            json.RawMessage `json:"updated_at"`
	BypassActors         json.RawMessage `json:"bypass_actors"`
	CurrentUserCanBypass json.RawMessage `json:"current_user_can_bypass"`
	Conditions           json.RawMessage `json:"conditions"`
	Rules                json.RawMessage `json:"rules"`
}

func validateOptionalGithubRulesetTimestamp(data json.RawMessage, field string) error {
	if len(data) == 0 {
		return nil
	}
	if string(data) == "null" {
		return fmt.Errorf("ruleset detail %s must be a date-time string", field)
	}
	var timestamp time.Time
	if err := json.Unmarshal(data, &timestamp); err != nil {
		return fmt.Errorf("decode ruleset detail %s: %w", field, err)
	}
	return nil
}

const (
	maxRulesetRecords             = 256
	maxRulesetRules               = 64
	maxRulesetPages               = 3
	githubTrustStatusProvider     = "provider-reported"
	githubVerificationReasonValid = "valid"
)

// githubTagPatternMatches implements the small glob domain GitHub exposes for
// ruleset tag patterns. A pattern may be returned as a tag label or as a
// fully-qualified refs/tags selector; neither form is treated as a raw manual
// selector outside the provider boundary.
func githubTagPatternMatches(pattern, tag string) bool {
	if pattern == "" {
		return false
	}
	if pattern == "~ALL" {
		return true
	}
	if pattern == "~DEFAULT_BRANCH" {
		return false
	}
	candidate := tag
	if strings.HasPrefix(pattern, "refs/tags/") {
		candidate = "refs/tags/" + tag
	}
	return githubTagGlobMatches(pattern, candidate)
}

func githubRulesetTagPatternMatches(pattern, tag string) bool {
	return githubTagPatternMatches(pattern, tag)
}

type githubTagGlobRange struct {
	first rune
	last  rune
}

type githubTagGlobToken struct {
	kind          byte
	literal       rune
	ranges        []githubTagGlobRange
	globstar      bool
	globstarSlash bool
}

const (
	githubTagGlobLiteral byte = iota
	githubTagGlobStar
	githubTagGlobQuestion
	githubTagGlobClass
)

func readGithubTagGlobClassRune(pattern []rune, index int) (rune, int, bool) {
	if index >= len(pattern) {
		return 0, index, false
	}
	if pattern[index] == '\\' {
		return 0, index, false
	}
	return pattern[index], index + 1, true
}

// parseGithubTagGlobClass parses one positive fnmatch character class. GitHub
// protection patterns do not need complement classes here; rejecting them and
// any class that could match '/' keeps pathname matching fail-closed.
func parseGithubTagGlobClass(pattern []rune, start int) (githubTagGlobToken, int, bool) {
	if start >= len(pattern) || pattern[start] != '[' {
		return githubTagGlobToken{}, start, false
	}
	index := start + 1
	if index >= len(pattern) || pattern[index] == '^' || pattern[index] == '!' {
		return githubTagGlobToken{}, start, false
	}
	ranges := make([]githubTagGlobRange, 0, 1)
	for {
		if index >= len(pattern) {
			return githubTagGlobToken{}, start, false
		}
		if pattern[index] == ']' {
			if len(ranges) == 0 {
				return githubTagGlobToken{}, start, false
			}
			return githubTagGlobToken{kind: githubTagGlobClass, ranges: ranges}, index + 1, true
		}
		if pattern[index] == '[' {
			return githubTagGlobToken{}, start, false
		}
		first, next, ok := readGithubTagGlobClassRune(pattern, index)
		if !ok || first == '/' {
			return githubTagGlobToken{}, start, false
		}
		index = next
		// A leading hyphen is literal in a positive fnmatch class. Do not
		// parse a range when the first member is '-', so [-a] denotes '-'
		// or 'a' rather than a range beginning at '-'.
		if first != '-' && index < len(pattern) && pattern[index] == '-' && index+1 < len(pattern) && pattern[index+1] != ']' {
			last, rangeEnd, rangeOK := readGithubTagGlobClassRune(pattern, index+1)
			if !rangeOK || last == '/' || first > last || (first <= '/' && '/' <= last) {
				return githubTagGlobToken{}, start, false
			}
			ranges = append(ranges, githubTagGlobRange{first: first, last: last})
			index = rangeEnd
			continue
		}
		ranges = append(ranges, githubTagGlobRange{first: first, last: first})
	}
}

func parseGithubTagGlob(pattern string) ([]githubTagGlobToken, bool) {
	// GitHub ruleset fnmatch does not support backslash quoting. Reject it
	// before parsing classes as well, so no parser path can reinterpret it as
	// an escape and produce a false-positive protection match.
	if strings.ContainsRune(pattern, '\\') {
		return nil, false
	}
	patternRunes := []rune(pattern)
	tokens := make([]githubTagGlobToken, 0, len(patternRunes))
	for index := 0; index < len(patternRunes); {
		switch patternRunes[index] {
		case '[':
			token, next, ok := parseGithubTagGlobClass(patternRunes, index)
			if !ok {
				return nil, false
			}
			tokens = append(tokens, token)
			index = next
		case ']':
			return nil, false
		case '{', '}':
			// Brace expansion is not part of the supported GitHub pattern subset.
			return nil, false
		case '*':
			end := index
			for end < len(patternRunes) && patternRunes[end] == '*' {
				end++
			}
			isGlobstar := end-index >= 2
			tokens = append(tokens, githubTagGlobToken{
				kind:          githubTagGlobStar,
				globstar:      isGlobstar,
				globstarSlash: isGlobstar && end < len(patternRunes) && patternRunes[end] == '/',
			})
			index = end
		case '?':
			tokens = append(tokens, githubTagGlobToken{kind: githubTagGlobQuestion})
			index++
		default:
			tokens = append(tokens, githubTagGlobToken{kind: githubTagGlobLiteral, literal: patternRunes[index]})
			index++
		}
	}
	return tokens, true
}

func githubTagGlobClassMatches(ranges []githubTagGlobRange, value rune) bool {
	if value == '/' {
		return false
	}
	for _, classRange := range ranges {
		if classRange.first <= value && value <= classRange.last {
			return true
		}
	}
	return false
}

func githubTagGlobMatches(pattern, value string) bool {
	tokens, valid := parseGithubTagGlob(pattern)
	if !valid {
		return false
	}
	valueRunes := []rune(value)
	cache := make(map[[2]int]bool)
	seen := make(map[[2]int]bool)
	var match func(int, int) bool
	match = func(patternIndex, valueIndex int) bool {
		key := [2]int{patternIndex, valueIndex}
		if seen[key] {
			return cache[key]
		}
		seen[key] = true
		matched := false
		switch {
		case patternIndex == len(tokens):
			matched = valueIndex == len(valueRunes)
		case tokens[patternIndex].kind == githubTagGlobStar:
			starEnd := patternIndex + 1
			if tokens[patternIndex].globstarSlash {
				// GitHub's FNM_PATHNAME-compatible `**/` matches zero or more
				// complete directory components. The slash belongs to this
				// construct, so `release/**/*` also matches `release/v1`.
				if starEnd < len(tokens) && tokens[starEnd].kind == githubTagGlobLiteral && tokens[starEnd].literal == '/' {
					matched = match(starEnd+1, valueIndex)
					for index := valueIndex; !matched && index < len(valueRunes); index++ {
						if valueRunes[index] == '/' {
							matched = match(starEnd+1, index+1)
						}
					}
				}
			} else if tokens[patternIndex].globstar {
				matched = match(starEnd, valueIndex)
				if !matched && valueIndex < len(valueRunes) {
					matched = match(patternIndex, valueIndex+1)
				}
			} else {
				matched = match(starEnd, valueIndex)
				if !matched && valueIndex < len(valueRunes) && valueRunes[valueIndex] != '/' {
					matched = match(patternIndex, valueIndex+1)
				}
			}
		case tokens[patternIndex].kind == githubTagGlobQuestion:
			matched = valueIndex < len(valueRunes) && valueRunes[valueIndex] != '/' && match(patternIndex+1, valueIndex+1)
		case tokens[patternIndex].kind == githubTagGlobClass:
			matched = valueIndex < len(valueRunes) && githubTagGlobClassMatches(tokens[patternIndex].ranges, valueRunes[valueIndex]) && match(patternIndex+1, valueIndex+1)
		default:
			matched = valueIndex < len(valueRunes) && tokens[patternIndex].literal == valueRunes[valueIndex] && match(patternIndex+1, valueIndex+1)
		}
		cache[key] = matched
		return matched
	}
	return match(0, 0)
}

func validGithubTagNamePattern(operator, pattern string) bool {
	if pattern == "" {
		return false
	}
	switch operator {
	case "starts_with":
	case "ends_with":
	case "contains":
	case "regex":
		re, err := regexp.Compile(pattern)
		return err == nil && re != nil
	default:
		return false
	}
	return true
}

func validGithubTagVerification(record githubTagObjectRecord) bool {
	return record.Verification.Verified && strings.EqualFold(strings.TrimSpace(record.Verification.Reason), githubVerificationReasonValid)
}

// verifyWorkflowTagSelectorUnambiguous ensures GitHub's short workflow_dispatch
// selector cannot resolve to a branch with the same label as the verified tag.
// A missing heads ref is the expected no-collision result; all other provider
// failures and malformed successful responses fail closed at the policy boundary.
func (s *GithubBuildConfigService) verifyWorkflowTagSelectorUnambiguous(ctx context.Context, config *model.GithubBuildConfig, tag string) error {
	path, err := githubRepoPath(config.Repo, "/git/ref/heads/"+url.PathEscape(tag))
	if err != nil {
		return err
	}
	resp, err := s.ghReq(ctx, config, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		var apiErr *GithubAPIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			return nil
		}
		return fmt.Errorf("verify workflow tag selector collision: %w", err)
	}
	defer resp.Body.Close()

	var record githubRefRecord
	if err := decodeGithubJSON(resp, "verify workflow tag selector collision", &record); err != nil {
		return err
	}
	expectedRef := "refs/heads/" + tag
	if record.Ref != expectedRef || record.Object.Type != "commit" || !validGithubSourceSHA(record.Object.SHA) {
		return &GithubContractError{
			Operation: "verify workflow tag selector collision",
			Cause:     errors.New("provider returned an invalid branch ref response"),
		}
	}
	return &WorkflowRefApprovalError{Reason: "workflow tag selector collides with a branch of the same label"}
}

func rulesetRefNameMatches(condition *githubRulesetRefNameCondition, tag string) bool {
	if condition == nil || len(condition.Include) == 0 {
		return false
	}
	for _, pattern := range condition.Exclude {
		if githubRulesetTagPatternMatches(pattern, tag) {
			return false
		}
	}
	for _, pattern := range condition.Include {
		if githubRulesetTagPatternMatches(pattern, tag) {
			return true
		}
	}
	return false
}

type githubRulesetProtection struct {
	hasUpdateRule   bool
	hasDeletionRule bool
}

func validateGithubRulesetBypassActors(actors []githubRulesetBypassActor) error {
	for _, actor := range actors {
		switch actor.ActorType {
		case "Integration", "OrganizationAdmin", "RepositoryRole", "Team", "DeployKey", "User":
		default:
			return fmt.Errorf("unsupported ruleset bypass actor type %q", actor.ActorType)
		}
		switch actor.ActorType {
		case "Integration", "RepositoryRole", "Team", "User":
			if actor.ActorID == nil || *actor.ActorID <= 0 {
				return errors.New("ruleset bypass actor has no positive actor_id")
			}
		case "DeployKey", "OrganizationAdmin":
			if actor.ActorID != nil && *actor.ActorID <= 0 {
				return errors.New("ruleset bypass actor has an invalid actor_id")
			}
		}
		switch actor.BypassMode {
		case "always", "exempt":
		case "pull_request":
			return errors.New("pull_request bypass mode is not valid for tag rulesets")
		default:
			return fmt.Errorf("unsupported ruleset bypass mode %q", actor.BypassMode)
		}
	}
	return nil
}

func validateGithubRulesetBypassPolicy(ruleset githubRepositoryRulesetRecord) error {
	if ruleset.BypassActors == nil || ruleset.CurrentUserCanBypass == nil {
		return errors.New("ruleset bypass metadata is missing or not visible")
	}
	if err := validateGithubRulesetBypassActors(*ruleset.BypassActors); err != nil {
		return err
	}
	switch *ruleset.CurrentUserCanBypass {
	case "never":
	case "always", "pull_requests_only", "exempt":
		return &WorkflowRefApprovalError{Reason: "workflow tag matches an active repository ruleset with bypass permission"}
	default:
		return fmt.Errorf("unsupported current_user_can_bypass value %q", *ruleset.CurrentUserCanBypass)
	}
	if len(*ruleset.BypassActors) != 0 {
		return &WorkflowRefApprovalError{Reason: "workflow tag matches an active repository ruleset with bypass actors"}
	}
	return nil
}

func evaluateRulesetTagProtection(ruleset githubRepositoryRulesetRecord, tag string) (githubRulesetProtection, error) {
	if ruleset.Conditions == nil || !rulesetRefNameMatches(ruleset.Conditions.RefName, tag) {
		return githubRulesetProtection{}, nil
	}
	if err := validateGithubRulesetRules(ruleset.Target, ruleset.Rules); err != nil {
		return githubRulesetProtection{}, err
	}
	if err := validateGithubRulesetBypassPolicy(ruleset); err != nil {
		return githubRulesetProtection{}, err
	}
	if len(ruleset.Rules) > maxRulesetRules {
		return githubRulesetProtection{}, errors.New("provider returned too many ruleset rules")
	}
	protection := githubRulesetProtection{}
	for _, rule := range ruleset.Rules {
		switch rule.Type {
		case "tag_name_pattern":
			// Parse documented metadata, but do not use its semantics as a
			// protection selector. Ref protection comes from conditions.ref_name
			// plus update/deletion.
		case "creation", "required_linear_history", "merge_queue", "required_deployments",
			"required_signatures", "pull_request", "required_status_checks", "non_fast_forward",
			"workflows", "copilot_code_review", "code_scanning", "license_compliance_scanning",
			"file_path_restriction", "max_file_path_length", "file_extension_restriction", "max_file_size",
			"commit_author_email_pattern", "commit_message_pattern", "committer_email_pattern", "branch_name_pattern":
			// These known rules do not weaken tag immutability. Their parameters
			// are validated by the ruleset decoder but are not part of this
			// protection decision.
		case "update":
			if protection.hasUpdateRule || (rule.ParametersPresent && !validGithubUpdateRuleParameters(rule)) {
				return githubRulesetProtection{}, errors.New("ruleset update rule is duplicated or malformed")
			}
			protection.hasUpdateRule = true
		case "deletion":
			if protection.hasDeletionRule || rule.ParametersPresent {
				return githubRulesetProtection{}, errors.New("ruleset deletion rule is duplicated or malformed")
			}
			protection.hasDeletionRule = true
		default:
			// The JSON decoder rejects unknown rule types. This branch is kept
			// fail-closed if the in-memory representation is constructed directly.
			return githubRulesetProtection{}, fmt.Errorf("unsupported or missing ruleset rule type %q", rule.Type)
		}
	}
	return protection, nil
}

func validGithubUpdateRuleParameters(rule githubRulesetRule) bool {
	return rule.ParametersPresent && rule.Parameters != nil && rule.UpdateAllowsFetchAndMerge != nil
}

func validateGithubRulesetRules(target string, rules []githubRulesetRule) error {
	for _, rule := range rules {
		if rule.Type != "update" {
			continue
		}
		if !rule.ParametersPresent {
			if target != "tag" {
				return errors.New("branch ruleset update rule requires parameters")
			}
			continue
		}
		if !validGithubUpdateRuleParameters(rule) {
			return errors.New("ruleset update rule parameters are malformed")
		}
	}
	return nil
}

func activeRulesetTargetsWorkflowTag(ruleset githubRepositoryRulesetRecord, tag string) bool {
	if ruleset.ID <= 0 || ruleset.Target != "tag" || ruleset.Enforcement != "active" || ruleset.Conditions == nil || !rulesetRefNameMatches(ruleset.Conditions.RefName, tag) {
		return false
	}
	return true
}

// githubWorkflowRulesetRecord is one captured tag-ruleset detail inside a
// request-scoped snapshot. Identity/metadata checks that do not depend on a
// candidate tag are applied once when the snapshot loads; raw rules and bypass
// payloads stay undecoded until a tag proves the ruleset is applicable. That
// keeps a disabled or non-matching payload from rejecting an otherwise
// eligible tag while still fetching every detail at most once per ruleset id.
type githubWorkflowRulesetRecord struct {
	raw  githubRepositoryRulesetDetail
	base githubRepositoryRulesetRecord
	err  error
}

// fetchRulesetDetailRecord performs the provider GET for one ruleset summary
// and applies every tag-independent contract check to the captured payload.
func fetchRulesetDetailRecord(ctx context.Context, s *GithubBuildConfigService, config *model.GithubBuildConfig, summary githubRulesetSummary) (githubRepositoryRulesetDetail, githubRepositoryRulesetRecord, error) {
	var rawDetail githubRepositoryRulesetDetail
	if summary.ID <= 0 {
		return rawDetail, githubRepositoryRulesetRecord{}, &GithubContractError{Operation: "verify repository ruleset detail", Cause: errors.New("ruleset summary has no positive id")}
	}
	path, err := githubRepoPath(config.Repo, fmt.Sprintf("/rulesets/%d?includes_parents=true", summary.ID))
	if err != nil {
		return rawDetail, githubRepositoryRulesetRecord{}, err
	}
	resp, err := s.ghReq(ctx, config, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return rawDetail, githubRepositoryRulesetRecord{}, fmt.Errorf("verify repository ruleset detail: %w", err)
	}
	defer resp.Body.Close()
	if err := decodeGithubJSON(resp, "verify repository ruleset detail", &rawDetail); err != nil {
		return rawDetail, githubRepositoryRulesetRecord{}, err
	}
	if rawDetail.ID == nil || *rawDetail.ID != summary.ID {
		return rawDetail, githubRepositoryRulesetRecord{}, &GithubContractError{Operation: "verify repository ruleset detail", Cause: errors.New("ruleset detail id does not match summary")}
	}
	if *rawDetail.ID <= 0 || rawDetail.Name == nil || strings.TrimSpace(*rawDetail.Name) == "" || rawDetail.Source == nil || strings.TrimSpace(*rawDetail.Source) == "" || rawDetail.SourceType == nil {
		return rawDetail, githubRepositoryRulesetRecord{}, &GithubContractError{Operation: "verify repository ruleset detail", Cause: errors.New("ruleset detail is missing required metadata")}
	}
	switch *rawDetail.SourceType {
	case "Repository", "Organization", "Enterprise":
	default:
		return rawDetail, githubRepositoryRulesetRecord{}, &GithubContractError{Operation: "verify repository ruleset detail", Cause: fmt.Errorf("ruleset detail has an invalid source_type %q", *rawDetail.SourceType)}
	}
	if err := validateOptionalGithubRulesetTimestamp(rawDetail.CreatedAt, "created_at"); err != nil {
		return rawDetail, githubRepositoryRulesetRecord{}, &GithubContractError{Operation: "verify repository ruleset detail", Cause: err}
	}
	if err := validateOptionalGithubRulesetTimestamp(rawDetail.UpdatedAt, "updated_at"); err != nil {
		return rawDetail, githubRepositoryRulesetRecord{}, &GithubContractError{Operation: "verify repository ruleset detail", Cause: err}
	}
	if rawDetail.Target == nil || *rawDetail.Target != "tag" {
		return rawDetail, githubRepositoryRulesetRecord{}, &GithubContractError{Operation: "verify repository ruleset detail", Cause: errors.New("ruleset detail has an invalid target")}
	}
	if rawDetail.Enforcement == nil {
		return rawDetail, githubRepositoryRulesetRecord{}, &GithubContractError{Operation: "verify repository ruleset detail", Cause: errors.New("ruleset detail has an invalid enforcement")}
	}
	switch *rawDetail.Enforcement {
	case "active", "evaluate", "disabled":
	default:
		return rawDetail, githubRepositoryRulesetRecord{}, &GithubContractError{Operation: "verify repository ruleset detail", Cause: errors.New("ruleset detail has an invalid enforcement")}
	}
	detail := githubRepositoryRulesetRecord{
		ID:          *rawDetail.ID,
		Target:      *rawDetail.Target,
		Enforcement: *rawDetail.Enforcement,
		SourceType:  *rawDetail.SourceType,
		Source:      *rawDetail.Source,
	}
	if string(rawDetail.Conditions) == "null" {
		return rawDetail, githubRepositoryRulesetRecord{}, &GithubContractError{Operation: "verify repository ruleset detail", Cause: errors.New("ruleset conditions must be an object")}
	}
	if len(rawDetail.Conditions) != 0 {
		var conditions githubRulesetConditions
		if err := json.Unmarshal(rawDetail.Conditions, &conditions); err != nil {
			return rawDetail, githubRepositoryRulesetRecord{}, &GithubContractError{Operation: "verify repository ruleset detail", Cause: fmt.Errorf("decode conditions: %w", err)}
		}
		detail.Conditions = &conditions
	}
	if detail.Target == "tag" {
		if err := validateGithubTagRulesetConditions(detail.Conditions); err != nil {
			return rawDetail, githubRepositoryRulesetRecord{}, &GithubContractError{Operation: "verify repository ruleset detail", Cause: err}
		}
	}
	return rawDetail, detail, nil
}

// applyTagScopedRulesetDetail mirrors the original applicability-gated tail of
// the per-tag detail decode: only an active tag ruleset whose ref_name
// condition matches the candidate tag has its bypass list and rules decoded and
// validated. Everything else returns the base record untouched.
func applyTagScopedRulesetDetail(rawDetail githubRepositoryRulesetDetail, detail githubRepositoryRulesetRecord, tag string) (githubRepositoryRulesetRecord, error) {
	if detail.Target != "tag" || detail.Enforcement != "active" {
		return detail, nil
	}
	if !activeRulesetTargetsWorkflowTag(detail, tag) {
		return detail, nil
	}
	if len(rawDetail.BypassActors) != 0 && string(rawDetail.BypassActors) != "null" {
		var actors []githubRulesetBypassActor
		if err := json.Unmarshal(rawDetail.BypassActors, &actors); err != nil {
			return githubRepositoryRulesetRecord{}, &GithubContractError{Operation: "verify repository ruleset detail", Cause: fmt.Errorf("decode bypass_actors: %w", err)}
		}
		detail.BypassActors = &actors
	}
	if len(rawDetail.CurrentUserCanBypass) != 0 && string(rawDetail.CurrentUserCanBypass) != "null" {
		var currentUserCanBypass string
		if err := json.Unmarshal(rawDetail.CurrentUserCanBypass, &currentUserCanBypass); err != nil {
			return githubRepositoryRulesetRecord{}, &GithubContractError{Operation: "verify repository ruleset detail", Cause: fmt.Errorf("decode current_user_can_bypass: %w", err)}
		}
		detail.CurrentUserCanBypass = &currentUserCanBypass
	}
	if len(rawDetail.Rules) == 0 {
		return detail, nil
	}
	if string(rawDetail.Rules) == "null" {
		return githubRepositoryRulesetRecord{}, &GithubContractError{Operation: "verify repository ruleset detail", Cause: errors.New("ruleset rules cannot be null")}
	}
	if err := json.Unmarshal(rawDetail.Rules, &detail.Rules); err != nil {
		return githubRepositoryRulesetRecord{}, &GithubContractError{Operation: "verify repository ruleset detail", Cause: fmt.Errorf("decode rules: %w", err)}
	}
	if err := validateGithubRulesetRules(detail.Target, detail.Rules); err != nil {
		return githubRepositoryRulesetRecord{}, &GithubContractError{Operation: "verify repository ruleset detail", Cause: err}
	}
	return detail, nil
}

// workflowRulesetSnapshot is a request-scoped view of the repository's active
// tag rulesets. Pages are listed once and each ruleset detail is fetched at
// most once per ruleset id; every tag applicability decision afterwards is
// local. A failed detail fetch is retained as that record's error so it can be
// surfaced deterministically instead of being masked by an earlier policy
// rejection.
type workflowRulesetSnapshot struct {
	records []githubWorkflowRulesetRecord
	count   int
}

// loadWorkflowRulesetSnapshot lists the tag rulesets and captures each detail
// payload exactly once. Pagination bounds and record limits match the
// per-candidate path they replace.
func (s *GithubBuildConfigService) loadWorkflowRulesetSnapshot(ctx context.Context, config *model.GithubBuildConfig) (workflowRulesetSnapshot, error) {
	snapshot := workflowRulesetSnapshot{}
	path, err := githubRepoPath(config.Repo, "/rulesets?targets=tag&includes_parents=true&per_page=100&page=1")
	if err != nil {
		return snapshot, err
	}
	seen := make(map[int64]struct{})
	for page := 0; page < maxRulesetPages; page++ {
		if err := ctx.Err(); err != nil {
			return snapshot, &GithubTransportError{Operation: "verify repository rulesets", Cause: err}
		}
		resp, requestErr := s.ghReq(ctx, config, http.MethodGet, path, nil, http.StatusOK)
		if requestErr != nil {
			return snapshot, fmt.Errorf("verify repository rulesets: %w", requestErr)
		}
		var summaries []githubRulesetSummary
		decodeErr := decodeGithubJSON(resp, "verify repository rulesets", &summaries)
		next, hasNext, linkErr := nextGithubLink(resp.Header.Get("Link"))
		resp.Body.Close()
		if decodeErr != nil {
			return snapshot, decodeErr
		}
		if linkErr != nil {
			return snapshot, &GithubContractError{Operation: "verify repository rulesets", Cause: linkErr}
		}
		snapshot.count += len(summaries)
		if snapshot.count > maxRulesetRecords {
			return snapshot, &GithubContractError{Operation: "verify repository rulesets", Cause: errors.New("provider returned too many repository rulesets")}
		}
		for _, summary := range summaries {
			if _, duplicate := seen[summary.ID]; duplicate {
				// A duplicated summary id is fetched and evaluated once even if
				// the provider repeats it across pages.
				continue
			}
			seen[summary.ID] = struct{}{}
			raw, base, detailErr := fetchRulesetDetailRecord(ctx, s, config, summary)
			snapshot.records = append(snapshot.records, githubWorkflowRulesetRecord{raw: raw, base: base, err: detailErr})
		}
		if !hasNext {
			break
		}
		if page == maxRulesetPages-1 {
			return snapshot, &GithubContractError{Operation: "verify repository rulesets", Cause: fmt.Errorf("pagination exceeds %d pages", maxRulesetPages)}
		}
		path, err = inheritedRulesetPagePath(next)
		if err != nil {
			return snapshot, &GithubContractError{Operation: "verify repository rulesets", Cause: err}
		}
	}
	return snapshot, nil
}

// isWorkflowRulesetPolicyError reports whether err is an ordinary ruleset
// policy rejection rather than a malformed payload or provider failure.
func isWorkflowRulesetPolicyError(err error) bool {
	var approvalErr *WorkflowRefApprovalError
	return errors.As(err, &approvalErr)
}

// verifyProtected evaluates one tag against the captured snapshot without any
// provider I/O. It keeps the original semantics that an applicable ruleset
// must expose update and deletion protection with an empty bypass list, while
// preferring an applicable fatal provider/payload failure over an ordinary
// policy rejection so a later provider failure is never hidden.
func (snapshot workflowRulesetSnapshot) verifyProtected(tag string) error {
	foundApplicableRuleset := false
	var effectiveProtection githubRulesetProtection
	var fatalErr error
	var policyErr error
	for _, record := range snapshot.records {
		if record.err != nil {
			if fatalErr == nil {
				fatalErr = record.err
			}
			continue
		}
		detail, err := applyTagScopedRulesetDetail(record.raw, record.base, tag)
		if err != nil {
			if fatalErr == nil {
				fatalErr = err
			}
			continue
		}
		if !activeRulesetTargetsWorkflowTag(detail, tag) {
			continue
		}
		foundApplicableRuleset = true
		protection, err := evaluateRulesetTagProtection(detail, tag)
		if err != nil {
			if isWorkflowRulesetPolicyError(err) {
				if policyErr == nil {
					policyErr = err
				}
			} else if fatalErr == nil {
				fatalErr = err
			}
			continue
		}
		effectiveProtection.hasUpdateRule = effectiveProtection.hasUpdateRule || protection.hasUpdateRule
		effectiveProtection.hasDeletionRule = effectiveProtection.hasDeletionRule || protection.hasDeletionRule
	}
	if fatalErr != nil {
		return &GithubContractError{Operation: "verify repository ruleset detail", Cause: fatalErr}
	}
	if policyErr != nil {
		return policyErr
	}
	if foundApplicableRuleset && effectiveProtection.hasUpdateRule && effectiveProtection.hasDeletionRule {
		return nil
	}
	if snapshot.count == 0 {
		return &GithubContractError{Operation: "verify repository rulesets", Cause: errors.New("provider returned no repository rulesets")}
	}
	return &WorkflowRefApprovalError{Reason: "workflow tag is not covered by an active immutable repository ruleset without bypass actors"}
}

func validateGithubTagRulesetConditions(conditions *githubRulesetConditions) error {
	if conditions == nil || conditions.RefName == nil {
		return errors.New("tag ruleset conditions must include ref_name")
	}
	return nil
}

func inheritedRulesetPagePath(path string) (string, error) {
	u, err := url.Parse(path)
	if err != nil || u.Path == "" {
		return "", errors.New("invalid GitHub ruleset pagination path")
	}
	query := u.Query()
	query.Set("targets", "tag")
	query.Set("includes_parents", "true")
	u.RawQuery = query.Encode()
	return u.EscapedPath() + "?" + u.RawQuery, nil
}

// verifyModernProtectedWorkflowTag inspects repository rulesets, including
// inherited parent rulesets. Missing, unsupported, forbidden, or ambiguous
// ruleset metadata is never treated as proof of protection. An explicitly empty
// bypass list is required because any bypass actor could bypass protection for
// the configured workflow selector; exact workflow path/SHA readiness remains
// enforced separately by verifyWorkflowAvailable.
//
// This entry point captures a fresh request-scoped snapshot so approval,
// preparation, and dispatch always re-read provider policy; it never reuses a
// catalog snapshot.
func (s *GithubBuildConfigService) verifyModernProtectedWorkflowTag(ctx context.Context, config *model.GithubBuildConfig, tag string) error {
	snapshot, err := s.loadWorkflowRulesetSnapshot(ctx, config)
	if err != nil {
		return err
	}
	return snapshot.verifyProtected(tag)
}

// verifyProtectedWorkflowTag delegates to the supported modern ruleset surface.
// Modern rulesets (requested with includes_parents=true) aggregate effective
// update and deletion rules across every applicable active tag ruleset, while
// every applicable ruleset must expose an empty bypass list and current-user
// value of never. Permission/provider failures and malformed successful
// responses fail closed; no bypass actor is accepted.
func (s *GithubBuildConfigService) verifyProtectedWorkflowTag(ctx context.Context, config *model.GithubBuildConfig, tag string) error {
	return s.verifyModernProtectedWorkflowTag(ctx, config, tag)
}

const maxWorkflowTagPages = 3

// maxWorkflowTagCandidateConcurrency bounds how many listed candidates may be
// evaluated concurrently. Each candidate performs a small fixed number of
// provider requests, so a small window keeps the catalogue inside the
// controller's unchanged timeout without a per-candidate guard or unbounded
// fan-out.
const maxWorkflowTagCandidateConcurrency = 4

// workflowTagCandidateOutcome records one candidate's local result slot so a
// concurrent worker never appends to shared state and listing order is
// preserved independently of completion order.
type workflowTagCandidateOutcome struct {
	option WorkflowTagOption
	ok     bool
}

// resolveWorkflowTag resolves one provider-derived tag label and requires the
// GitHub ref to point at an annotated tag object whose signature is verified
// and whose nested object is exactly a commit. Lightweight tags, unverified
// tags, malformed refs, and missing provider objects all fail closed.
func (s *GithubBuildConfigService) resolveWorkflowTag(ctx context.Context, config *model.GithubBuildConfig, tag string, enforceSelectorPolicy bool) (WorkflowExecutionIdentity, error) {
	requestedTag := tag
	tag, record, err := s.resolveWorkflowTagRef(ctx, config, tag)
	if err != nil {
		return WorkflowExecutionIdentity{}, s.classifyWorkflowSelectorError(ctx, config, "refs/tags/"+requestedTag, err)
	}
	return s.resolveWorkflowTagIdentity(ctx, config, tag, record, enforceSelectorPolicy)
}

// resolveWorkflowTagRef resolves the annotated tag ref for one provider-derived
// tag label. The returned record is the listed ref object; a missing or
// malformed ref fails closed.
func (s *GithubBuildConfigService) resolveWorkflowTagRef(ctx context.Context, config *model.GithubBuildConfig, tag string) (string, githubRefRecord, error) {
	tag, err := workflowTagLabel(tag)
	if err != nil {
		return "", githubRefRecord{}, err
	}
	if config == nil {
		return "", githubRefRecord{}, errors.New("GitHub build config is missing")
	}
	ref := "refs/tags/" + tag
	path, err := githubRepoPath(config.Repo, "/git/ref/tags/"+url.PathEscape(tag))
	if err != nil {
		return "", githubRefRecord{}, err
	}
	resp, err := s.ghReq(ctx, config, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return "", githubRefRecord{}, fmt.Errorf("resolve workflow tag: %w", err)
	}
	defer resp.Body.Close()
	var record githubRefRecord
	if err := decodeGithubJSON(resp, "resolve workflow tag", &record); err != nil {
		return "", githubRefRecord{}, err
	}
	if record.Ref != ref || !validGithubSourceSHA(record.Object.SHA) {
		return "", githubRefRecord{}, &GithubContractError{
			Operation: "resolve workflow tag",
			Cause:     errors.New("workflow tag ref identity is malformed"),
		}
	}
	if record.Object.Type == "commit" {
		return "", githubRefRecord{}, &WorkflowRefApprovalError{
			Reason: "workflow tag is lightweight and cannot be approved",
		}
	}
	if record.Object.Type != "tag" {
		return "", githubRefRecord{}, &GithubContractError{
			Operation: "resolve workflow tag",
			Cause:     errors.New("workflow tag ref does not point to an annotated tag object"),
		}
	}
	return tag, record, nil
}

// resolveWorkflowTagIdentity resolves the annotated tag object behind an
// already-listed ref and requires a verified signature whose nested object is
// exactly a commit. The ref lookup already proved repository reachability, so a
// missing nested object is provider inconsistency rather than a selector
// approval problem.
func (s *GithubBuildConfigService) resolveWorkflowTagIdentity(ctx context.Context, config *model.GithubBuildConfig, tag string, record githubRefRecord, enforceSelectorPolicy bool) (WorkflowExecutionIdentity, error) {
	ref := "refs/tags/" + tag
	tagPath, err := githubRepoPath(config.Repo, "/git/tags/"+url.PathEscape(record.Object.SHA))
	if err != nil {
		return WorkflowExecutionIdentity{}, err
	}
	tagResp, err := s.ghReq(ctx, config, http.MethodGet, tagPath, nil, http.StatusOK)
	if err != nil {
		return WorkflowExecutionIdentity{}, fmt.Errorf("resolve workflow tag object: %w", err)
	}
	defer tagResp.Body.Close()
	var tagRecord githubTagObjectRecord
	if err := decodeGithubJSON(tagResp, "resolve workflow tag object", &tagRecord); err != nil {
		return WorkflowExecutionIdentity{}, err
	}
	identity, err := verifiedWorkflowTagIdentity(ref, record.Object.SHA, tagRecord)
	if err != nil {
		return WorkflowExecutionIdentity{}, err
	}
	if enforceSelectorPolicy {
		if err := s.verifyWorkflowTagSelectorUnambiguous(ctx, config, tag); err != nil {
			return WorkflowExecutionIdentity{}, err
		}
	}
	return identity, nil
}

// ResolveWorkflowTag resolves a provider-derived tag for the tag-policy
// boundary. Unlike normal catalog reads, it rejects a branch sharing the
// workflow_dispatch short selector.
func (s *GithubBuildConfigService) ResolveWorkflowTag(ctx context.Context, config *model.GithubBuildConfig, tag string) (WorkflowExecutionIdentity, error) {
	return s.resolveWorkflowTag(ctx, config, tag, true)
}

// resolveWorkflowExecution resolves the selected workflow tag for catalog
// identity. GetAvailableVersions applies the approval gate first; tag-policy
// collision checks remain at the approval/build boundary. The shared resolver
// classifies selector 404s while leaving errors for a resolved tag object intact.
func (s *GithubBuildConfigService) resolveWorkflowExecution(ctx context.Context, config *model.GithubBuildConfig) (WorkflowExecutionIdentity, error) {
	ref, err := workflowExecutionRef(config)
	if err != nil {
		return WorkflowExecutionIdentity{}, err
	}
	return s.resolveWorkflowTag(ctx, config, strings.TrimPrefix(ref, "refs/tags/"), false)
}

// classifyWorkflowSelectorError turns a missing approved workflow tag into an
// approval problem. A 404 on a ref endpoint is ambiguous because GitHub also
// returns it when the repository is missing or invisible to the PAT, so the
// selector is only reclassified after a successful repository lookup proves
// reachability; otherwise the original provider error is preserved. Other
// provider or transport failures keep their original classification.
func (s *GithubBuildConfigService) classifyWorkflowSelectorError(ctx context.Context, config *model.GithubBuildConfig, ref string, err error) error {
	if err == nil || !isGithubNotFoundError(err) || config == nil {
		return err
	}
	repoPath, pathErr := githubRepoPath(config.Repo, "")
	if pathErr != nil {
		return err
	}
	// One bounded extra request only on the 404 path: without it a typo in
	// owner/name or an unreadable repository would be reported as an approval
	// problem, which the operator cannot remediate by approving a tag.
	repoResp, repoErr := s.ghReq(ctx, config, http.MethodGet, repoPath, nil, http.StatusOK)
	if repoErr != nil {
		return err
	}
	repoResp.Body.Close()
	return &WorkflowRefApprovalError{Reason: fmt.Sprintf("workflow selector %q is not available", ref)}
}

// workflowTagCandidate is one annotated tag occurrence discovered while
// listing provider tag refs. The listed object SHA is retained so the annotated
// object can be resolved directly without a redundant per-tag ref GET.
type workflowTagCandidate struct {
	tag       string
	objectSHA string
}

// listWorkflowTagCandidates lists every provider tag ref within the existing
// page bound and validates its shape before any per-candidate I/O. Lightweight
// tags and malformed ref entries are not candidates; a listed annotated ref is
// admitted with its listed object SHA so resolution never repeats the
// /git/ref/tags/<tag> lookup. Pagination Link validation and page bounds match
// the previous per-candidate listing.
func (s *GithubBuildConfigService) listWorkflowTagCandidates(ctx context.Context, config *model.GithubBuildConfig) ([]workflowTagCandidate, error) {
	path, err := githubRepoPath(config.Repo, "/git/refs/tags?per_page=100&page=1")
	if err != nil {
		return nil, err
	}
	candidates := make([]workflowTagCandidate, 0)
	for page := 0; page < maxWorkflowTagPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, &GithubTransportError{Operation: "list workflow tags", Cause: err}
		}
		resp, err := s.ghReq(ctx, config, http.MethodGet, path, nil, http.StatusOK)
		if err != nil {
			return nil, err
		}
		var refs []githubRefRecord
		if err := decodeGithubJSON(resp, "list workflow tags", &refs); err != nil {
			resp.Body.Close()
			return nil, err
		}
		next, hasNext, err := nextGithubLink(resp.Header.Get("Link"))
		resp.Body.Close()
		if err != nil {
			return nil, &GithubContractError{Operation: "list workflow tags", Cause: err}
		}
		for _, ref := range refs {
			if !strings.HasPrefix(ref.Ref, "refs/tags/") || ref.Object.Type != "tag" {
				// Lightweight tags are not candidates; they are not surfaced as
				// selectable options and cannot be approved by label.
				continue
			}
			candidates = append(candidates, workflowTagCandidate{
				tag:       strings.TrimPrefix(ref.Ref, "refs/tags/"),
				objectSHA: ref.Object.SHA,
			})
		}
		if !hasNext {
			break
		}
		if page == maxWorkflowTagPages-1 {
			return nil, &GithubContractError{Operation: "list workflow tags", Cause: fmt.Errorf("pagination exceeds %d pages", maxWorkflowTagPages)}
		}
		path = next
	}
	return candidates, nil
}

// resolveListedWorkflowTag verifies the annotated tag object identified by the
// provider's own listed object SHA, then applies the same short-selector branch
// collision policy as ResolveWorkflowTag. The tag ref GET is intentionally
// omitted because the list response already supplied the object identity.
func (s *GithubBuildConfigService) resolveListedWorkflowTag(ctx context.Context, config *model.GithubBuildConfig, tag, listedObjectSHA string) (WorkflowExecutionIdentity, error) {
	tag, err := workflowTagLabel(tag)
	if err != nil {
		return WorkflowExecutionIdentity{}, err
	}
	if config == nil {
		return WorkflowExecutionIdentity{}, errors.New("GitHub build config is missing")
	}
	if !validGithubSourceSHA(listedObjectSHA) {
		return WorkflowExecutionIdentity{}, &GithubContractError{
			Operation: "resolve workflow tag",
			Cause:     errors.New("workflow tag is missing or lightweight"),
		}
	}
	tagPath, err := githubRepoPath(config.Repo, "/git/tags/"+url.PathEscape(listedObjectSHA))
	if err != nil {
		return WorkflowExecutionIdentity{}, err
	}
	tagResp, err := s.ghReq(ctx, config, http.MethodGet, tagPath, nil, http.StatusOK)
	if err != nil {
		return WorkflowExecutionIdentity{}, fmt.Errorf("resolve workflow tag object: %w", err)
	}
	defer tagResp.Body.Close()
	var tagRecord githubTagObjectRecord
	if err := decodeGithubJSON(tagResp, "resolve workflow tag object", &tagRecord); err != nil {
		return WorkflowExecutionIdentity{}, err
	}
	identity, err := verifiedWorkflowTagIdentity("refs/tags/"+tag, listedObjectSHA, tagRecord)
	if err != nil {
		return WorkflowExecutionIdentity{}, err
	}
	if err := s.verifyWorkflowTagSelectorUnambiguous(ctx, config, tag); err != nil {
		return WorkflowExecutionIdentity{}, err
	}
	return identity, nil
}

// verifiedWorkflowTagIdentity applies the shared annotated-tag contract: the
// fetched object must be the exact listed object, carry an accepted verified
// signature, and contain a commit.
func verifiedWorkflowTagIdentity(ref, listedObjectSHA string, tagRecord githubTagObjectRecord) (WorkflowExecutionIdentity, error) {
	if tagRecord.SHA != listedObjectSHA || tagRecord.Object.Type != "commit" || !validGithubSourceSHA(tagRecord.Object.SHA) {
		return WorkflowExecutionIdentity{}, &GithubContractError{
			Operation: "resolve workflow tag object",
			Cause:     errors.New("workflow tag is not a verified annotated commit tag with an accepted verification reason"),
		}
	}
	if validGithubTagVerification(tagRecord) {
		return WorkflowExecutionIdentity{Ref: ref, SHA: tagRecord.Object.SHA, VerificationReason: githubVerificationReasonValid, TrustStatus: githubTrustStatusProvider}, nil
	}
	if tagRecord.Verification.Verified {
		return WorkflowExecutionIdentity{}, &GithubContractError{
			Operation: "resolve workflow tag object",
			Cause:     errors.New("workflow tag is not a verified annotated commit tag with an accepted verification reason"),
		}
	}
	reason := strings.ToLower(strings.TrimSpace(tagRecord.Verification.Reason))
	switch reason {
	case "gpgverify_error", "gpgverify_unavailable":
		return WorkflowExecutionIdentity{}, &GithubTransportError{
			Operation: "verify workflow tag signature",
			Cause:     errors.New("signature verification service is unavailable"),
		}
	case "unsigned", "expired_key", "not_signing_key", "unknown_signature_type",
		"no_user", "unverified_email", "bad_email", "unknown_key", "malformed_signature", "invalid":
		return WorkflowExecutionIdentity{}, &WorkflowRefApprovalError{
			Reason: "workflow tag signature is not verified",
		}
	default:
		return WorkflowExecutionIdentity{}, &GithubContractError{
			Operation: "resolve workflow tag object",
			Cause:     errors.New("workflow tag is not a verified annotated commit tag with an accepted verification reason"),
		}
	}
}

// isWorkflowTagAbortError reports whether a candidate-stage error is a provider
// or transport failure that must abort the whole catalog rather than merely
// exclude one candidate.
func isWorkflowTagAbortError(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *GithubAPIError
	if errors.As(err, &apiErr) {
		return true
	}
	var transportErr *GithubTransportError
	return errors.As(err, &transportErr)
}

// processWorkflowTagCandidate evaluates one listed candidate. Local ruleset
// policy is applied first so rejected or inapplicable candidates avoid all
// tag-specific provider I/O. It returns a non-nil error only for a failure that
// must abort the catalog; an ineligible candidate returns (zero, false, nil).
func (s *GithubBuildConfigService) processWorkflowTagCandidate(ctx context.Context, config *model.GithubBuildConfig, workflow string, snapshot workflowRulesetSnapshot, candidate workflowTagCandidate) (WorkflowTagOption, bool, error) {
	if err := ctx.Err(); err != nil {
		return WorkflowTagOption{}, false, &GithubTransportError{Operation: "list workflow tags", Cause: err}
	}
	if protectionErr := snapshot.verifyProtected(candidate.tag); protectionErr != nil {
		if isWorkflowRulesetPolicyError(protectionErr) {
			return WorkflowTagOption{}, false, nil
		}
		return WorkflowTagOption{}, false, protectionErr
	}
	if err := ctx.Err(); err != nil {
		return WorkflowTagOption{}, false, &GithubTransportError{Operation: "list workflow tags", Cause: err}
	}
	identity, resolveErr := s.resolveListedWorkflowTag(ctx, config, candidate.tag, candidate.objectSHA)
	if resolveErr != nil {
		// A tag can be removed or have invalid signature metadata between the
		// list and resolve calls. Such a tag is simply not selectable;
		// provider transport/API failures remain visible and fail closed.
		if isWorkflowTagAbortError(resolveErr) {
			return WorkflowTagOption{}, false, resolveErr
		}
		return WorkflowTagOption{}, false, nil
	}
	if err := ctx.Err(); err != nil {
		return WorkflowTagOption{}, false, &GithubTransportError{Operation: "list workflow tags", Cause: err}
	}
	if availableErr := s.verifyWorkflowAvailable(ctx, config, workflow, identity.SHA); availableErr != nil {
		if isWorkflowTagAbortError(availableErr) {
			return WorkflowTagOption{}, false, availableErr
		}
		return WorkflowTagOption{}, false, nil
	}
	return WorkflowTagOption{Tag: candidate.tag, Label: candidate.tag}, true, nil
}

// ListWorkflowTagOptions returns a bounded, provider-derived list of tag
// labels that are signed annotated tags and contain the current Windows
// workflow with an active workflow_dispatch trigger. It never returns refs,
// SHAs, verification payloads, or credentials to the admin client.
//
// Provider work is hoisted out of the per-tag loop: tag refs are listed within
// the existing page bound, one request-scoped ruleset snapshot is captured
// (each page once, each ruleset detail at most once per id), and candidates are
// then evaluated with at most maxWorkflowTagCandidateConcurrency in flight.
// Successful labels are returned newest version first, independent of
// completion order; any aborting provider/transport failure yields no partial
// catalog.
func (s *GithubBuildConfigService) ListWorkflowTagOptions(ctx context.Context, config *model.GithubBuildConfig) ([]WorkflowTagOption, error) {
	if config == nil {
		return nil, errors.New("GitHub build config is missing")
	}
	if strings.TrimSpace(config.Repo) == "" {
		return nil, &GithubBuildRepositoryNotConfiguredError{}
	}
	if err := validateGithubRepo(config.Repo); err != nil {
		return nil, err
	}
	workflow, err := WorkflowFilenameForPlatform(string(PlatformWindows))
	if err != nil {
		return nil, err
	}
	candidates, err := s.listWorkflowTagCandidates(ctx, config)
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		// A lightweight-only or empty catalogue needs no ruleset policy reads.
		return []WorkflowTagOption{}, nil
	}
	snapshot, err := s.loadWorkflowRulesetSnapshot(ctx, config)
	if err != nil {
		return nil, err
	}
	outcomes := make([]workflowTagCandidateOutcome, len(candidates))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(maxWorkflowTagCandidateConcurrency)
	admittedAll := true
	for index := range candidates {
		if err := groupCtx.Err(); err != nil {
			admittedAll = false
			break
		}
		index := index
		group.Go(func() error {
			option, ok, err := s.processWorkflowTagCandidate(groupCtx, config, workflow, snapshot, candidates[index])
			outcomes[index] = workflowTagCandidateOutcome{option: option, ok: ok}
			return err
		})
	}
	if err := group.Wait(); err != nil {
		// The errgroup records the initiating failure before it cancels
		// siblings, so a sibling's post-cancellation transport error is never
		// reported here. Return no partial catalogue.
		var contractErr *GithubContractError
		if config.Token == "" &&
			errors.As(err, &contractErr) &&
			isGithubRulesetBypassMetadataUnavailable(contractErr) {
			return nil, &GithubBuildPATNotConfiguredError{}
		}
		return nil, err
	}
	if !admittedAll {
		// Not every candidate was admitted and no worker initiated a failure:
		// the parent context was cancelled. errgroup cancels its derived
		// context when Wait returns, so only the parent context is consulted
		// here; a post-Wait derived-context cancellation is normal completion,
		// not a failure.
		if err := ctx.Err(); err != nil {
			return nil, &GithubTransportError{Operation: "list workflow tags", Cause: err}
		}
		return nil, &GithubContractError{Operation: "list workflow tags", Cause: errors.New("workflow tag catalog was interrupted")}
	}
	options := make([]WorkflowTagOption, 0, len(outcomes))
	seen := make(map[string]struct{})
	for _, outcome := range outcomes {
		if !outcome.ok {
			continue
		}
		if _, duplicate := seen[outcome.option.Tag]; duplicate {
			return nil, &GithubContractError{Operation: "list workflow tags", Cause: errors.New("provider returned duplicate workflow tag")}
		}
		seen[outcome.option.Tag] = struct{}{}
		options = append(options, outcome.option)
	}
	sort.SliceStable(options, func(i, j int) bool {
		return compareSemver(strings.TrimPrefix(options[i].Tag, "workflow-v"), strings.TrimPrefix(options[j].Tag, "workflow-v")) > 0
	})
	return options, nil
}

func (s *GithubBuildConfigService) validateWorkflowRefPolicy(ctx context.Context, config *model.GithubBuildConfig) (WorkflowExecutionIdentity, error) {
	ref, err := workflowExecutionRef(config)
	if err != nil {
		return WorkflowExecutionIdentity{}, &WorkflowRefApprovalError{Reason: "configured selector is invalid"}
	}
	if _, err := approvedWorkflowRef(ref); err != nil {
		return WorkflowExecutionIdentity{}, err
	}
	if err := s.verifyProtectedWorkflowTag(ctx, config, strings.TrimPrefix(ref, "refs/tags/")); err != nil {
		return WorkflowExecutionIdentity{}, err
	}
	var execution WorkflowExecutionIdentity
	if strings.HasPrefix(ref, "refs/tags/") {
		execution, err = s.ResolveWorkflowTag(ctx, config, strings.TrimPrefix(ref, "refs/tags/"))
	} else {
		execution, err = s.resolveWorkflowExecution(ctx, config)
	}
	if err != nil {
		return WorkflowExecutionIdentity{}, err
	}
	return execution, nil
}

// WorkflowFilenameForPlatform is the single application-owned workflow map.
// The configured repository supplies the executable workflow; users never
// select a filename.
func WorkflowFilenameForPlatform(platform string) (string, error) {
	switch platform {
	case string(PlatformWindows):
		return windowsWorkflowFilename, nil
	case string(PlatformLinux):
		return linuxWorkflowFilename, nil
	case string(PlatformAndroid):
		return androidWorkflowFilename, nil
	default:
		return "", fmt.Errorf("no GitHub workflow is mapped for platform %q", platform)
	}
}

// GithubProviderConfigurationError means a build cannot be submitted through
// the production provider path. It is intentionally raised before a build row
// is persisted, so the API never creates a row that can only enter a dead
// local-file queue.
type GithubProviderConfigurationError struct {
	Cause error
}

func (e *GithubProviderConfigurationError) Error() string {
	return fmt.Sprintf("GitHub build provider is not ready: %v", e.Cause)
}

func (e *GithubProviderConfigurationError) Unwrap() error { return e.Cause }

// GithubBuildRepositoryNotConfiguredError marks the initial setup state where
// the operator has not saved a GitHub repository for client builds.
type GithubBuildRepositoryNotConfiguredError struct{}

func (*GithubBuildRepositoryNotConfiguredError) Error() string {
	return "GitHub build repository is not configured"
}

// GithubBuildPATNotConfiguredError marks an approval setup state that cannot
// progress until the operator saves a GitHub PAT in GitHub Build settings.
type GithubBuildPATNotConfiguredError struct{}

func (*GithubBuildPATNotConfiguredError) Error() string {
	return "GitHub build PAT is not configured"
}

// ProductionCapabilityUnavailableError means the platform is valid in the
// typed custom-build domain but its production completion path is not yet
// validated.
type ProductionCapabilityUnavailableError struct {
	Platform   string
	Capability string
}

func (e *ProductionCapabilityUnavailableError) Error() string {
	return fmt.Sprintf("production capability %q is unavailable for platform %q", e.Capability, e.Platform)
}

// RequireProductionBuildCapability is the single backend capability gate for
// production build execution and completion. Windows x64 and Linux x64 are
// enabled after live GitHub Actions evidence (runs 34932397075 / 35031534442).
// Android remains a valid enum value for typed settings/preset data, but
// cannot enter this provider path until it is validated and explicitly
// re-enabled.
func RequireProductionBuildCapability(platform string) error {
	if err := ValidateCustomPlatform(platform); err != nil {
		return err
	}
	if platform != string(PlatformWindows) && platform != string(PlatformLinux) {
		return &ProductionCapabilityUnavailableError{
			Platform:   platform,
			Capability: "production build execution and completion",
		}
	}
	return nil
}

// RequireConfiguredPublicKey enforces the runtime key-file/config contract at
// the custom-build boundary. Startup remains compatible with installations
// that intentionally have no key yet; only a build dispatch requires one.
func RequireConfiguredPublicKey() error {
	if err := global.Config.Rustdesk.RequirePublicKey(); err != nil {
		return &GithubProviderConfigurationError{Cause: err}
	}
	return nil
}

// RequireDispatchPublicKey rejects a missing typed workflow key after normal
// BuildSpec normalization. This keeps direct provider callers fail-closed even
// when they are not running through the admin DispatchTest controller.
func RequireDispatchPublicKey(params map[string]any) error {
	value, ok := params["key"].(string)
	if !ok {
		return &GithubProviderConfigurationError{Cause: &config.PublicKeyConfigurationError{Reason: "public key is missing"}}
	}
	if err := config.ValidatePublicKeyMaterial(value); err != nil {
		return &GithubProviderConfigurationError{Cause: err}
	}
	return nil
}

type githubWorkflowRecord struct {
	State string `json:"state"`
}

type githubWorkflowFileRecord struct {
	Type     string `json:"type"`
	Path     string `json:"path"`
	SHA      string `json:"sha"`
	Content  string `json:"content"`
	Encoding string `json:"encoding"`
}

// workflowDeclaresDispatch recognizes the GitHub Actions YAML trigger forms
// used by the owned workflows without turning the provider boundary into a
// general-purpose YAML interpreter. It accepts a block mapping, an inline
// sequence, and an inline mapping under the top-level "on" key.
func workflowDeclaresDispatch(content string) bool {
	lines := strings.Split(strings.TrimPrefix(content, "\ufeff"), "\n")
	for index, line := range lines {
		line = stripWorkflowYAMLComment(line)
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || leadingWorkflowYAMLSpaces(line) != 0 {
			continue
		}
		key, value, ok := splitWorkflowYAMLKey(trimmed)
		if !ok || key != "on" {
			continue
		}
		if workflowDispatchInline(value) {
			return true
		}
		if strings.TrimSpace(value) != "" {
			continue
		}
		childIndent := -1
		for _, child := range lines[index+1:] {
			child = stripWorkflowYAMLComment(child)
			if strings.TrimSpace(child) == "" {
				continue
			}
			indent := leadingWorkflowYAMLSpaces(child)
			if indent <= 0 {
				break
			}
			if childIndent < 0 {
				childIndent = indent
			}
			if indent == childIndent {
				childKey, _, childOK := splitWorkflowYAMLKey(strings.TrimSpace(child))
				if childOK && childKey == "workflow_dispatch" {
					return true
				}
			}
		}
	}
	return false
}

func leadingWorkflowYAMLSpaces(line string) int {
	for index, char := range line {
		if char != ' ' && char != '\t' {
			return index
		}
	}
	return len(line)
}

func splitWorkflowYAMLKey(line string) (key, value string, ok bool) {
	colon := strings.IndexByte(line, ':')
	if colon < 0 {
		return "", "", false
	}
	key = strings.Trim(strings.TrimSpace(line[:colon]), "\"'")
	return key, strings.TrimSpace(line[colon+1:]), key != ""
}

func workflowDispatchInline(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	if strings.HasPrefix(value, "[") || strings.HasPrefix(value, "{") {
		value = strings.Trim(value, "[]{} ")
		for _, item := range strings.Split(value, ",") {
			item = strings.Trim(strings.TrimSpace(item), "\"'")
			itemKey, _, hasKey := splitWorkflowYAMLKey(item)
			if item == "workflow_dispatch" || (hasKey && itemKey == "workflow_dispatch") {
				return true
			}
		}
		return false
	}
	return strings.Trim(value, "\"'") == "workflow_dispatch"
}

func stripWorkflowYAMLComment(line string) string {
	var quote rune
	escaped := false
	for index, char := range line {
		if escaped {
			escaped = false
			continue
		}
		if quote != 0 && char == '\\' && quote == '"' {
			escaped = true
			continue
		}
		if char == '\'' || char == '"' {
			if quote == 0 {
				quote = char
			} else if quote == char {
				quote = 0
			}
			continue
		}
		if char == '#' && quote == 0 && (index == 0 || line[index-1] == ' ' || line[index-1] == '\t') {
			return line[:index]
		}
	}
	return line
}

// verifyWorkflowAvailable confirms that the configured repository owns the
// fixed workflow for this build platform at the exact immutable workflow SHA,
// with workflow_dispatch and the required DeskForge identity guard.
// GitHub's repository-contents API officially supports a commit SHA in ref;
// the actions/workflows endpoint does not provide the same immutable-file
// contract. The REST error is deliberately preserved so callers can distinguish
// terminal configuration failures from retryable provider outages.
func (s *GithubBuildConfigService) verifyWorkflowAvailable(ctx context.Context, config *model.GithubBuildConfig, workflow, workflowSHA string) error {
	workflowSHA = strings.TrimSpace(workflowSHA)
	if !validGithubSourceSHA(workflowSHA) {
		return &GithubContractError{
			Operation: "workflow readiness",
			Cause:     errors.New("workflow readiness requires the resolved immutable workflow SHA"),
		}
	}
	path, err := githubRepoPath(config.Repo, "/contents/.github/workflows/"+url.PathEscape(workflow)+"?ref="+url.QueryEscape(workflowSHA))
	if err != nil {
		return err
	}
	resp, err := s.ghReq(ctx, config, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return fmt.Errorf("workflow %q readiness request: %w", workflow, err)
	}
	defer resp.Body.Close()

	var fileRecord githubWorkflowFileRecord
	if err := decodeGithubJSON(resp, "workflow readiness file", &fileRecord); err != nil {
		return fmt.Errorf("workflow %q readiness response: %w", workflow, err)
	}
	expectedPath := ".github/workflows/" + workflow
	if fileRecord.Type != "file" || fileRecord.Path != expectedPath || !validGithubSourceSHA(fileRecord.SHA) {
		return &GithubContractError{
			Operation: "workflow readiness",
			Cause:     fmt.Errorf("workflow %q is not a file at the resolved workflow SHA", workflow),
		}
	}
	if fileRecord.Encoding != "base64" || fileRecord.Content == "" {
		return &GithubContractError{
			Operation: "workflow readiness",
			Cause:     fmt.Errorf("workflow %q contents are missing or not base64 encoded", workflow),
		}
	}
	encodedContent := strings.Join(strings.Fields(fileRecord.Content), "")
	content, err := base64.StdEncoding.DecodeString(encodedContent)
	if err != nil {
		return &GithubContractError{Operation: "workflow readiness", Cause: fmt.Errorf("workflow %q contents are invalid base64: %w", workflow, err)}
	}
	workflowContent := string(content)
	if !workflowDeclaresDispatch(workflowContent) {
		return &GithubContractError{
			Operation: "workflow readiness",
			Cause:     fmt.Errorf("workflow %q does not declare a workflow_dispatch trigger", workflow),
		}
	}
	if !strings.Contains(workflowContent, workflowIdentityGuardMarker) {
		return &GithubContractError{
			Operation: "workflow readiness",
			Cause:     errors.New("workflow does not declare the required identity guard"),
		}
	}
	statePath, err := githubRepoPath(config.Repo, "/actions/workflows/"+workflow)
	if err != nil {
		return err
	}
	stateResp, err := s.ghReq(ctx, config, http.MethodGet, statePath, nil, http.StatusOK)
	if err != nil {
		return fmt.Errorf("workflow %q state request: %w", workflow, err)
	}
	defer stateResp.Body.Close()
	var stateRecord githubWorkflowRecord
	if err := decodeGithubJSON(stateResp, "workflow readiness state", &stateRecord); err != nil {
		return fmt.Errorf("workflow %q state response: %w", workflow, err)
	}
	if stateRecord.State != "active" {
		return &GithubContractError{
			Operation: "workflow readiness",
			Cause:     fmt.Errorf("workflow %q is not active (state=%q)", workflow, stateRecord.State),
		}
	}
	return nil
}

// GithubBuildConfigSnapshot is the validated provider configuration captured at
// the create boundary. It is intentionally an in-memory value: credentials
// are needed by the provider request but are never copied into a build row.
type GithubBuildConfigSnapshot struct {
	Repo                        string
	Token                       string
	PayloadKey                  string
	WorkflowRef                 string
	WorkflowRefApproved         bool
	WorkflowRefProviderVerified bool
	WorkflowRefApprovalSHA      string
}

// ProviderConfig materializes the snapshot for one provider request without
// exposing it to persistence or API response serialization.
func (c GithubBuildConfigSnapshot) ProviderConfig() *model.GithubBuildConfig {
	return &model.GithubBuildConfig{
		Repo:                        c.Repo,
		Token:                       c.Token,
		PayloadKey:                  c.PayloadKey,
		Branch:                      c.WorkflowRef,
		WorkflowRefApproved:         c.WorkflowRefApproved,
		WorkflowRefProviderVerified: c.WorkflowRefProviderVerified,
		WorkflowRefApprovalSHA:      c.WorkflowRefApprovalSHA,
	}
}

// PreparedGithubBuild contains the provider configuration snapshot plus
// immutable version identity selected from the configured repository. It is
// created at the API create boundary and consumed by dispatch.
type PreparedGithubBuild struct {
	Config   GithubBuildConfigSnapshot
	Identity VersionIdentity
}

// PrepareBuild validates all provider prerequisites before persistence: the
// strict repository, current credentials, fixed workflow mapping, and the
// selected version's immutable source/assets identity.
func (s *GithubBuildConfigService) PrepareBuild(ctx context.Context, platform, displayVersion string) (PreparedGithubBuild, error) {
	if err := RequireProductionBuildCapability(platform); err != nil {
		return PreparedGithubBuild{}, &GithubProviderConfigurationError{Cause: err}
	}
	workflow, err := WorkflowFilenameForPlatform(platform)
	if err != nil {
		return PreparedGithubBuild{}, &GithubProviderConfigurationError{Cause: err}
	}
	gcfg, err := s.Get()
	if err != nil {
		return PreparedGithubBuild{}, &GithubProviderConfigurationError{Cause: fmt.Errorf("load configuration: %w", err)}
	}
	if gcfg == nil {
		return PreparedGithubBuild{}, &GithubProviderConfigurationError{Cause: errors.New("configuration is missing")}
	}
	if err := validateGithubRepo(gcfg.Repo); err != nil {
		return PreparedGithubBuild{}, &GithubProviderConfigurationError{Cause: err}
	}
	if err := s.RequireWorkflowRefApproval(gcfg); err != nil {
		return PreparedGithubBuild{}, err
	}
	if gcfg.Token == "" {
		return PreparedGithubBuild{}, &GithubProviderConfigurationError{Cause: errors.New("PAT is not configured")}
	}
	if gcfg.PayloadKey == "" {
		return PreparedGithubBuild{}, &GithubProviderConfigurationError{Cause: errors.New("payload key is not configured")}
	}
	execution, err := s.validateWorkflowRefPolicy(ctx, gcfg)
	if err != nil {
		return PreparedGithubBuild{}, &GithubProviderConfigurationError{Cause: fmt.Errorf("resolve workflow execution identity: %w", err)}
	}
	if !strings.EqualFold(execution.SHA, gcfg.WorkflowRefApprovalSHA) {
		return PreparedGithubBuild{}, &WorkflowRefApprovalError{Reason: "provider tag resolved to a different commit than the approved tag"}
	}
	if err := s.verifyWorkflowAvailable(ctx, gcfg, workflow, execution.SHA); err != nil {
		return PreparedGithubBuild{}, &GithubProviderConfigurationError{
			Cause: fmt.Errorf("mapped workflow %q is not ready: %w", workflow, err),
		}
	}
	identity, err := s.resolveVersionWithConfig(ctx, gcfg, displayVersion, execution)
	if err != nil {
		return PreparedGithubBuild{}, &GithubProviderConfigurationError{Cause: fmt.Errorf("resolve version: %w", err)}
	}
	if identity.Repo != gcfg.Repo {
		return PreparedGithubBuild{}, &GithubProviderConfigurationError{Cause: fmt.Errorf("resolved version repository %q does not match configured repo", identity.Repo)}
	}
	return PreparedGithubBuild{
		Config: GithubBuildConfigSnapshot{
			Repo:                        gcfg.Repo,
			Token:                       gcfg.Token,
			PayloadKey:                  gcfg.PayloadKey,
			WorkflowRef:                 identity.WorkflowRef,
			WorkflowRefApproved:         gcfg.WorkflowRefApproved,
			WorkflowRefProviderVerified: gcfg.WorkflowRefProviderVerified,
			WorkflowRefApprovalSHA:      gcfg.WorkflowRefApprovalSHA,
		},
		Identity: identity,
	}, nil
}
