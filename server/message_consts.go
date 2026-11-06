// SPDX-License-Identifier: AGPL-3.0-or-later
// Shared user-facing literals and the chat-fallback helpers that read them.

package server

import "strings"

const (
	// Deletion guard shared by the task routes.
	errTaskBeingDeleted = "The task is being deleted"
	// Workspace file operations.
	errWsNoUploadFile     = "No file to upload (form field file)"
	errWsUploadParse      = "Upload handling failed or the size limit was exceeded: " // err.Error() is appended
	errWsUploadDirMissing = "The target directory does not exist"
	errWsCannotDeleteRoot = "The workspace root directory cannot be deleted"
	errWsTargetIsDir      = "The target path is a directory"
	errWsIsDir            = "It is a directory, so it cannot be read as a file"
	errWsFileNotFound     = "The file does not exist"
	errWsNotDir           = "Not a directory"
	errWsPathNotFound     = "The path does not exist"
	errWsIllegalPath      = "Invalid path"
	// Trigger validation.
	errTriggerCustomOnly   = "Triggers are supported only for custom agents"
	errTriggerToolSetEmpty = "For a tool-call trigger, select at least one tool"
	errTriggerNoCondition  = "Select at least one trigger condition (scheduled run / vulnerability found / goal achieved / task timeout / tool call / task created)"
	// Task templates.
	errTaskTemplateFieldTooLongFmt = "%s can be at most %d characters"
	errTaskTemplateNoFields        = "You must provide at least one of name, description, goal, category_id, or intercept_rules"
	errTaskTemplateRuleInvalid     = "The interception/allow rule is invalid: "
	errTaskTemplateNameConflict    = "This template name already exists"
	errTaskTemplateRequestTooLarge = "Request body is too large"
	// Audit source label and the LLM resolution failure reasons.
	sourceNameGlobalConfig      = "Global settings"
	reasonNoLLMAvailable        = "No usable LLM profile is available"
	reasonTaskLLMChainExhausted = "The task's LLM profile chain is out of quota"
	reasonLLMProfileInvalid     = "The LLM profile format or parameters are invalid"
	reasonLLMProfileNoAPIKey    = "The LLM profile has no API key"
	reasonLLMProfileMissing     = "LLM profile not found"
	// Task metadata edits.
	errTaskMetaNameTooLongFmt  = "A task name can be at most %d characters"
	errTaskMetaNameEmpty       = "The task name cannot be empty"
	errTaskMetaNoFields        = "Provide at least one of name or pinned"
	errTaskMetaRequestTooLarge = "Request body is too large"
	// Intent control and task control.
	errIntentCtrlReasonRequired    = "Enter a reason for deletion"
	errIntentCtrlOnlyDeletable     = "Only intents in the pending, running, or paused state can be deleted"
	errIntentCtrlOnlyPausedResume  = "Only paused intents can be resumed"
	errIntentCtrlOnlyRunningPause  = "Only a running intent can be paused"
	errIntentCtrlInheritedReadonly = "An inherited intent is read-only and cannot be controlled"
	errTaskCtrlBatchSizeFmt        = "The number of task_ids must be between 1 and %d"
	errTaskCtrlAlreadyPaused       = "The task is already paused"
	errTaskCtrlTerminalPause       = "A terminated task cannot be paused"
	errTaskCtrlDeleting            = "Cannot control the task while it is being deleted"
	// Task categories.
	errTaskCatBatchSizeFmt    = "The number of task_ids must be between 1 and %d"
	errTaskCatInvalidID       = "The task category id is invalid"
	errTaskCatNameConflict    = "The category name already exists"
	errTaskCatNameTooLong     = "The category name can be at most 80 characters"
	errTaskCatNameEmpty       = "The category name cannot be empty"
	errTaskCatRequestTooLarge = "Request body is too large"
	// ScopeSentry sync: parse, fetch and warning messages.
	errSSParseServicePrefix   = "Failed to parse the service response: "
	errSSParseAppPrefix       = "Failed to parse the app response: "
	errSSParseSubdomainPrefix = "Failed to parse the subdomain response: "
	warnSSTruncatedFmt        = "%s(%s) hit the %d-entry cap, truncated"
	errSSFetchFmt             = "Failed to fetch asset %s(%s): %v"
	warnSSUnknownAssetPrefix  = "Skipped an unknown asset type: "
	warnSSCompanyCreateFmt    = "Failed to create company %s: %v"
	warnSSProjectMetaFmt      = "Failed to fetch details for project %s: %v"
	errSSTargetsEmpty         = "Targets cannot be empty"
	errSSDimension            = "The dimension value must be either project or task"
	errSSParseTasksPrefix     = "Failed to parse the task list: "
	errSSListTasksPrefix      = "Failed to call list_tasks: "
	errSSParseProjectsPrefix  = "Failed to parse the project list: "
	errSSListProjectsPrefix   = "Failed to call list_projects_data: "
	errSSDataSourceNoURLFmt   = "No URL is set for data source %s. Please set it first"
	errSSDataSourceMissingFmt = "Data source %s does not exist. Please create it first"
	// Skill zip archives.
	errSkillZipUnsupported = "Unsupported compression method: %s (method %d), file %s. " +
		"recompress it with the Store or Deflate method." +
		" (in 7-Zip or WinRAR choose the Deflate method, or use the operating system's built-in archive tool or the command-line zip -r)."
	errSkillZipEncrypted = "The archive is encrypted (%s). Please upload an unencrypted zip file."
	errSkillZipParse     = "Failed to parse the archive file (must be zip format): %w"
	// Side questions.
	sideErrAnswerTimeout      = "The side question took longer than 120 seconds and was stopped."
	sideErrAnswerStopped      = "The answer was stopped."
	sideErrConcurrencyLimit   = "Side question requests reached the concurrency limit. Try again shortly."
	sideErrNoSnapshot         = "There is no context snapshot yet. Run the main agent first."
	sideErrRequestIDReused    = "The same request ID cannot be used for different questions."
	sideErrTaskArchiving      = "The task is being archived or deleted."
	sideErrBadQuestion        = "The question must be 1-4000 characters, and you must send a valid request ID with it."
	sideErrWorkerDeleted      = "The worker was deleted."
	sideErrTaskArchived       = "The task was archived or is being deleted."
	sideErrServiceUnavailable = "The side question service is unavailable."
	sideErrModelConfigChanged = "The model profile was deleted or changed. Run the main agent first to refresh the context."
	sideErrCtxNotSaved        = "The side question context has not been saved yet. Try again."
	// Management API: templates, tools, skills, agents and the database guard.
	errMgmtAPIReturned        = "The API returned %d: %s" // fmt.Sprintf
	errMgmtTmplVarPost        = "}} is not in this agent's allowlist"
	errMgmtTmplVarPre         = "Variable {{."
	errMgmtTmplSyntax         = "Template syntax error: " // err.Error() is appended
	errMgmtNoModelList        = "Failed to retrieve the model list"
	errMgmtParseRespFail      = "Failed to parse the response: " // err.Error() is appended
	errMgmtReqFail            = "Request failed: "               // err.Error() is appended
	errMgmtBuildReqFail       = "Failed to build the request: "  // err.Error() is appended
	errMgmtNoAPIKey           = "No API Key was provided"
	errMgmtLLMRefTimeout      = "Timed out waiting for the LLM configuration reference to be released. Please try again"
	errMgmtLLMRefChanged      = "The LLM configuration is being modified by a task or conversation. Please try again"
	errMgmtLLMActiveDelete    = "The currently active LLM configuration cannot be deleted. Activate a different configuration first"
	errMgmtSkillInstallFail   = "Installation failed: " // err.Error() is appended
	errMgmtSkillNoMDAfter     = "SKILL.md is missing after extraction"
	errMgmtSkillZipTooLarge   = "The uncompressed size is too large"
	errMgmtSkillFileTooLarge  = "File is too large: " // path is appended
	errMgmtSkillZipTooMany    = "The archive contains too many files"
	errMgmtSkillZipBadPath    = "The archive contains an invalid path " // entry name, ": " and the reason are appended
	errMgmtSkillExistsPost    = " (To overwrite, confirm and try again)"
	errMgmtSkillExistsPre     = "The skill already exists: "
	errMgmtSkillNamePost      = " (max 64 characters, must start with a letter, may contain only lowercase letters, digits, hyphens, or non-ASCII letters; spaces, dots, and path separators are not allowed)"
	errMgmtSkillNamePre       = "The skill name is invalid (taken from the name field in SKILL.md): "
	errMgmtSkillReadMDFail    = "Failed to read SKILL.md: " // err.Error() is appended
	errMgmtSkillNoMDInZip     = "SKILL.md was not found inside the archive"
	errMgmtSkillNoFile        = "No file was uploaded (form field file) or it exceeded the size limit"
	errMgmtSkillNameInvalid   = "The skill name is invalid"
	errMgmtToolDiscoverFail   = "Tool discovery failed: " // err.Error() is appended
	errMgmtMCPNotFound        = "MCP not found"
	errMgmtNotBuiltinTool     = "Not a built-in tool, or it does not exist: "
	errMgmtToolNotFound       = "Tool not found: "
	errMgmtNoBuiltinPrompt    = "This agent has no built-in default prompt, so it cannot be restored"
	errMgmtLLMProfileInvalid  = "The specified LLM configuration does not exist or is invalid"
	errMgmtLLMProfileIDFormat = "The llm_profile_id format is invalid"
	errMgmtBuiltinNoDelete    = "Built-in agents cannot be deleted"
	errMgmtBuiltinNoEditMeta  = "Built-in agents cannot have their name or description modified"
	errMgmtAgentKeyExists     = "The key already exists"
	errMgmtNameEmpty          = "The name cannot be empty"
	errMgmtAgentKeyFormat     = "key must start with a lowercase letter and use only lowercase letters, digits and underscores"
	errMgmtTaskHasAgents      = "Task deletion was cancelled because agents are still running"
	errMgmtTaskDeleting       = "The task is being deleted"
	errMgmtTaskIDInvalid      = "The task id is invalid"
	errMgmtPGUnavailable      = "Not connected to the admin console data source (PostgreSQL)"
	// Rule-mode chat fallback status.
	fallbackChatStatus = "(rule mode, LLM not configured) Current status: %d assets, %d pending intents, %d confirmed vulnerabilities.\nAvailable commands: inject an intent with \"intent ...\", and pass a hint to the planner with \"hint ...\"."
	// Task creation and rule-mode fallback replies.
	errLLMProfileNotFound       = "LLM configuration #%d not found, or its API Key is not set"
	errCreateTaskCompanyLimit   = "The linked companies are invalid: you can select at most %d valid companies"
	errCreateTaskSourceNotFound = "Source task #%d not found"
	errCreateTaskSourceLimit    = "You can link up to %d source tasks"
	fallbackHintRecorded        = "The hint has been recorded. The planner will read it next: "
	fallbackIntentInjected      = "Injected one high-priority intent: "
	// Web search probe, custom tools and category batch.
	errWebSearchProbeNoResults  = "The search returned 0 results (the request may have been throttled, or the proxy may not be connected)"
	errLLMTestNoAPIKey          = "No API Key was provided"
	errCustomUnknownKindFmt     = "Unknown tool kind: %s"
	errTaskCategoryBatchSizeFmt = "The number of task_ids must be between 1 and %d"
	// Chat readiness, task-deletion guards, notify, python and asset store.
	errChatLLMNotReady           = "Cannot start a conversation because the LLM is not ready: in System → LLM Settings, make sure there is an available and enabled configuration"
	errChatNoActiveLLMProfile    = "No LLM configuration is enabled: in System → LLM Settings, enable one, or specify the configuration to use for this conversation"
	errChatNoLLMProfile          = "No LLM configuration exists yet: add one under System → LLM settings"
	errMainAgentBusy             = "The main agent is still processing a previous message. Please try again shortly"
	errTaskDeletingNewMessage    = "A new message cannot be sent because the task is being deleted"
	errTaskDeletingNewSession    = "Cannot create a new session while the task is being deleted"
	errNotifyDigestRange         = "The summary interval must be between 1 and 1440 minutes"
	errNotifyBaseURLScheme       = "The link base address must start with http:// or https://"
	errPythonNotDetected         = "Python not found (neither python3 nor python is on PATH)"
	errAssetStoreDisabled        = "The asset store is not enabled"
	errLLMProfileInvalid         = "The LLM configuration id is invalid or duplicated"
	errCreateTaskCompanyInvalid  = "The linked company could not be found or is invalid"
	errCreateTaskCategoryInvalid = "The task category was not found or is invalid"
	errCreateTaskInterceptRules  = "The task-level interception rule is invalid: "
	errCreateTaskSourceInvalid   = "Source task ids are invalid or duplicated"
	errIntentNotRerunnable       = "Not in a re-runnable state (only blocked, exhausted, and stopped can be re-run)"
	errTaskDeletingIntentRerun   = "The task is being deleted, so the intent cannot be re-run"
	errTaskDeletingIntentControl = "The intent cannot be controlled because the task is being deleted"
	// Queue and round summaries.
	queuedConcurrencyLimitSummaryFmt = "Queued: the concurrency limit of %d is reached; it starts automatically when a slot frees up"
	timeoutFinalRoundSummaryFmt      = "Task timeout wrap-up and final verdict (round %d)"
	plannerRoundSummaryFmt           = "Planning round %d"
	queuedFIFOSummary                = "Queued: earlier tasks are waiting; it starts automatically in FIFO order"
	queuedNoLLMSummary               = "Queued: no LLM profile is currently usable; it starts automatically once one recovers"
	goalBreakdownRound0Summary       = "Initial goal breakdown"
	goallessTaskDoneSummary          = "Every goal is met and the directly injected intents have finished, so the task ends"
	// Built-in reporter agent.
	reporterAgentDescription = "Writes detailed vulnerability reports: triggered automatically when a vulnerability is found, it reviews the evidence and execution trail, then writes a Markdown report and records it on that vulnerability."
	reporterAgentName        = "Report Writer"
	// Notification settings.
	notifyTestSummary        = "This is a KUDETA notification channel test. If you received it, the channel is configured correctly."
	notifyTestClass          = "Connection test"
	notifyTestName           = "Test message · channel healthy"
	notifyErrChannelNotFound = "Notification channel not found"
	notifyErrDeliveryID      = "Delivery id is invalid"
	notifyErrKindUnregFmt    = "Channel kind %q is not registered"
	notifyErrChannelID       = "Channel id is invalid"
	notifyErrRateNegative    = "The rate limit cannot be negative"
	notifyErrModeInvalid     = "Delivery mode is invalid; expected realtime or digest"
	notifyErrNameEmpty       = "Channel name cannot be empty"
	notifyErrNameMissing     = "Enter a channel name"
	notifyErrKindInvalidFmt  = "Channel kind is invalid; expected one of: %s"
	notifyErrBadJSON         = "The request body is not valid JSON: "
	// Notification delivery.
	errDeliveryBatchAllUnparseable     = "Failed to parse all %d deliveries in the summary batch"
	errDeliverySnapshotParse           = "Failed to parse the event snapshot of delivery item #%d: %w"
	errDeliverySnapshotEmpty           = "The event snapshot for delivery item #%d is empty"
	errDeliveryRetryExhausted          = "Still failed after %d retries: %s"
	errDeliveryNoDeliveredCount        = "The channel did not report the number of messages sent (delivered=%d)"
	errDeliveryChannelLengthCapped     = "This message reached the channel length limit, so only the first %d were sent and the rest are deferred to the next batch"
	errDeliverySnapshotUnrenderable    = "Could not parse the event snapshot, so this vulnerability could not be turned into a message"
	errDeliveryChannelKindUnregistered = "Unregistered channel type: %q"
	// MCP transports.
	errMCPUnknownTransportFmt = "Unknown transport: %q"
	errMCPSSENoURL            = "The SSE transport has no URL"
	errMCPHTTPNoURL           = "The HTTP transport has no URL"
	errMCPStdioNoCommand      = "The stdio transport has no command"
	// Intent messaging and its task-state guards.
	// Goal operations.
	errGoalResumeNotPaused    = "Only paused tasks can be resumed"
	errGoalResumeTerminal     = "A terminated task cannot be resumed"
	errGoalReadAfterEdit      = "Failed to read the goal after updating it"
	errGoalReadAfterAdd       = "Failed to read back the goal after saving it"
	errGoalNotFound           = "Goal not found"
	errGoalTextEmpty          = "The goal text cannot be empty"
	errGoalTaskDeletingDelete = "Cannot delete the goal while the task is being deleted"
	errGoalTaskDeletingEdit   = "Cannot edit the goal while the task is being deleted"
	errGoalTaskDeletingAdd    = "Cannot add a goal while the task is being deleted"
	// Findings: traffic bindings and retests.
	auditFindingFollowUpSummary         = "User-submitted intent to exploit the vulnerability further"
	errFindingTrafficBindingIDsRequired = "binding_ids is required"
	errFindingTrafficVersionRequired    = "version and a valid request body are required"
	errFindingTrafficSelectRequired     = "Select traffic"
	errFindingTrafficInheritedReadonly  = "Inherited vulnerabilities are read-only and must be edited in the source task"
	errFindingRetestServiceStopping     = "The service is shutting down"
	errFindingRetestToolRequired        = "Enable and connect tools to the revalidation agent: "
	errFindingRetestAgentMissing        = "The vulnerability revalidation agent is missing or disabled. Configure retester in Agent Management"
	errFindingRetestNotesTooLong        = "The re-validation note can be up to 4000 characters"
	// Asset requirement.
	errAssetIDRequired = "asset_id is required"
	// Worker-side control conflict and wait messages.
	errIntentCtrlStateConflictFmt = "%w: the intent is no longer in the paused state"
	errDetachedWorkerNotReady     = "Worker is not ready yet"
	errWorkControlWaitFmt         = "An error occurred while waiting for intent %d to complete its %s wrap-up: %w"
	errWorkControlBusyFmt         = "%w: intent %d already has a %s control in progress"
	// Custom tool validation.
	errCustomToolUnknownKindPrefix  = "Unknown tool type: "
	errCustomToolShellNoExec        = "A shell tool declares the bash environment, so it has nothing to run"
	errCustomToolBadBody            = "Request body is invalid"
	errCustomToolEditCustomOnly     = "Only custom tools can be edited"
	errCustomToolKeyExists          = "This key already exists (built-in or custom tool)"
	errCustomToolHTTPSchemaRequired = "HTTP tools must specify a parameter JSON Schema (it cannot be empty)"
	errCustomToolKindInvalid        = "kind must be command, script, http or shell"
	errCustomToolKeyFormat          = "key must start with a lowercase letter and use only lowercase letters, digits and underscores"
	// Conversations: retest status, titles and validation.
	convRetestStoppedOrClosed  = "The retest stopped or the service shut down"
	convRetestStatusReadFailed = "Failed to read the retest state. Start it again"
	convRetestFailedToStart    = "Failed to start the retest"
	convAttachmentTitle        = "Attachment"
	convDefaultTitle           = "New conversation"
	convErrBusy                = "This conversation is still processing the previous message. Wait a moment"
	convErrMessageEmpty        = "The message cannot be empty"
	convErrIDsCount            = "ids must contain between 1 and %d entries"
	convErrBadConvID           = "Conversation id is invalid"
	convErrTitleEmpty          = "The title cannot be empty"
	convErrTitleOrPinned       = "Provide at least one of title or pinned"
	convErrTitleTooLong        = "The title can be at most %d characters"
	convErrLLMProfile          = "The selected LLM profile does not exist or has no API key"
	convErrAgentNotFound       = "Agent not found"
	convErrAgentKeyTooLong     = "agent_key can be at most %d characters"
	convErrAgentKeyEmpty       = "agent_key cannot be empty"
	convErrRequestTooLarge     = "Request body is too large"
	// Constraints.
	errConstraintKindInvalid        = "kind must be allow or deny"
	errConstraintTextEmpty          = "The constraint text cannot be empty"
	errConstraintTaskDeletingDelete = "Cannot delete the constraint while the task is being deleted"
	errConstraintTaskDeletingEdit   = "Cannot edit the constraint while the task is being deleted"
	errConstraintTaskDeletingAdd    = "Cannot add a constraint while the task is being deleted"
	// Chat uploads and citations.
	errChatUploadSaveFailed   = "Failed to save: "
	errChatUploadNoFile       = "No file to upload (form field file)"
	errChatUploadParse        = "Failed to parse the upload, or it exceeded the size limit: "
	errChatUploadMkdir        = "Failed to create directory: "
	errChatUploadTaskDeleting = "Cannot upload attachments while the task is being deleted"
	errChatUploadBadID        = "Invalid id"
	errChatUploadScopeInvalid = "scope must be task, session or staging"
	errChatMentionNotFoundFmt = "The cited %s #%d record does not exist or its type does not match. Remove it and select again"
	errChatMentionTooLarge    = "The cited content is too large. Reduce the citation records and try again"
	errChatMentionDataUnavail = "Citation data is currently unavailable"
	errChatMentionBadSearch   = "The citation type is invalid or the search term exceeds 200 characters"
	errChatMentionTooMany     = "A single message can cite up to 10 records"
	errChatMentionBadID       = "The citation ID is invalid. Please select again"
	// Task asset provenance.
	taskAssetSourceTaskSummary  = "Initialised from the task description or goal"
	taskAssetSourceAPISummary   = "Registered through the asset API"
	errCompanyNameConflict      = "The company name already exists"
	errTaskAssetRequestTooLarge = "Request body is too large"
)

// isDefaultConversationTitle reports whether title still counts as untitled:
// empty or the default title.
func isDefaultConversationTitle(title string) bool { return title == "" || title == convDefaultTitle }

// transcriptErrorSummary builds the parenthesized transcript error line, optional
// actor label first.
func transcriptErrorSummary(label, errMsg string) string {
	if label != "" {
		label += " "
	}
	return "(" + label + "error: " + errMsg + ")"
}

// fallbackCommand splits a rule-mode chat line into a command and its argument.
// The two verbs are recognized case-insensitively; the remainder is trimmed. An
// unrecognized line yields no command and the trimmed line as text.
func fallbackCommand(msg string) (cmd, text string) {
	m := strings.TrimSpace(msg)
	lower := strings.ToLower(m)
	for _, verb := range []string{"intent", "hint"} {
		if strings.HasPrefix(lower, verb) {
			return verb, strings.TrimSpace(m[len(verb):])
		}
	}
	return "", m
}
