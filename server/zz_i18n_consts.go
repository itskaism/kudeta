// SPDX-License-Identifier: AGPL-3.0-or-later
// Shared Korean user-facing literals and the chat-fallback helpers that read them.

package server

import "strings"

const (
	// Deletion guard shared by the task routes.
	errTaskBeingDeleted = "작업을 삭제하는 중입니다"
	// Workspace file operations.
	errWsNoUploadFile     = "업로드할 파일이 없습니다(폼 필드 file)"
	errWsUploadParse      = "업로드 처리에 실패했거나 크기 제한을 초과했습니다: " // err.Error() is appended
	errWsUploadDirMissing = "대상 디렉터리가 존재하지 않습니다"
	errWsCannotDeleteRoot = "작업 공간 루트 디렉터리는 삭제할 수 없습니다"
	errWsTargetIsDir      = "대상 경로가 디렉터리입니다"
	errWsIsDir            = "디렉터리이므로 파일로 읽을 수 없습니다"
	errWsFileNotFound     = "파일이 존재하지 않습니다"
	errWsNotDir           = "디렉터리가 아닙니다"
	errWsPathNotFound     = "경로가 존재하지 않습니다"
	errWsIllegalPath      = "잘못된 경로입니다"
	// Trigger validation.
	errTriggerCustomOnly   = "트리거는 사용자 지정 에이전트만 지원합니다"
	errTriggerToolSetEmpty = "도구 호출 트리거는 도구를 하나 이상 선택하세요"
	errTriggerNoCondition  = "트리거 조건을 하나 이상 선택하세요(정기 실행/취약점 발견/목표 달성/작업 시간 초과/도구 호출/작업 생성)"
	// Task templates.
	errTaskTemplateFieldTooLongFmt = "%s 항목은 최대 %d자까지 입력할 수 있습니다"
	errTaskTemplateNoFields        = "name, description, goal, category_id, intercept_rules 중 하나 이상을 제공해야 합니다"
	errTaskTemplateRuleInvalid     = "가로채기/허용 규칙이 올바르지 않습니다: "
	errTaskTemplateNameConflict    = "이미 존재하는 템플릿 이름입니다"
	errTaskTemplateRequestTooLarge = "요청 본문이 너무 큽니다"
	// Audit source label and the LLM resolution failure reasons.
	sourceNameGlobalConfig      = "전역 설정"
	reasonNoLLMAvailable        = "사용 가능한 LLM 설정이 없습니다"
	reasonTaskLLMChainExhausted = "작업 LLM 설정 체인의 할당량을 모두 소진했습니다"
	reasonLLMProfileInvalid     = "LLM 설정 형식 또는 매개변수가 올바르지 않습니다"
	reasonLLMProfileNoAPIKey    = "LLM 설정에 API Key 가 지정되지 않았습니다"
	reasonLLMProfileMissing     = "LLM 설정을 찾을 수 없습니다"
	// Task metadata edits.
	errTaskMetaNameTooLongFmt  = "작업 이름은 최대 %d자까지 입력할 수 있습니다"
	errTaskMetaNameEmpty       = "작업 이름은 비워 둘 수 없습니다"
	errTaskMetaNoFields        = "name 또는 pinned 중 하나는 반드시 제공해야 합니다"
	errTaskMetaRequestTooLarge = "요청 본문이 너무 큽니다"
	// Intent control and task control.
	errIntentCtrlReasonRequired    = "삭제 사유를 입력하세요"
	errIntentCtrlOnlyDeletable     = "대기 중·실행 중·일시정지 상태의 의도만 삭제할 수 있습니다"
	errIntentCtrlOnlyPausedResume  = "일시정지된 의도만 재개할 수 있습니다"
	errIntentCtrlOnlyRunningPause  = "실행 중인 의도만 일시정지할 수 있습니다"
	errIntentCtrlInheritedReadonly = "상속된 의도는 읽기 전용이라 제어할 수 없습니다"
	errTaskCtrlBatchSizeFmt        = "task_ids 개수는 1~%d개여야 합니다"
	errTaskCtrlAlreadyPaused       = "작업이 이미 일시정지되어 있습니다"
	errTaskCtrlTerminalPause       = "종료된 작업은 일시정지할 수 없습니다"
	errTaskCtrlDeleting            = "작업을 삭제하는 중이라 제어할 수 없습니다"
	// Task categories.
	errTaskCatBatchSizeFmt    = "task_ids 개수는 1~%d개여야 합니다"
	errTaskCatInvalidID       = "작업 분류 id 가 올바르지 않습니다"
	errTaskCatNameConflict    = "이미 존재하는 분류 이름입니다"
	errTaskCatNameTooLong     = "분류 이름은 최대 80자까지 입력할 수 있습니다"
	errTaskCatNameEmpty       = "분류 이름은 비워 둘 수 없습니다"
	errTaskCatRequestTooLarge = "요청 본문이 너무 큽니다"
	// ScopeSentry sync: parse, fetch and warning messages.
	errSSParseServicePrefix   = "service 응답을 해석하지 못했습니다: "
	errSSParseAppPrefix       = "app 응답을 해석하지 못했습니다: "
	errSSParseSubdomainPrefix = "subdomain 응답을 해석하지 못했습니다: "
	warnSSTruncatedFmt        = "%s(%s) 가 %d 건 상한에 도달해 잘렸습니다"
	errSSFetchFmt             = "%s(%s) 자산을 가져오지 못했습니다: %v"
	warnSSUnknownAssetPrefix  = "알 수 없는 자산 유형이라 건너뛰었습니다: "
	warnSSCompanyCreateFmt    = "회사 %s 생성에 실패했습니다: %v"
	warnSSProjectMetaFmt      = "프로젝트 %s 의 상세 정보를 가져오지 못했습니다: %v"
	errSSTargetsEmpty         = "targets 항목은 비워 둘 수 없습니다"
	errSSDimension            = "dimension 값은 project 또는 task 중 하나여야 합니다"
	errSSParseTasksPrefix     = "작업 목록을 해석하지 못했습니다: "
	errSSListTasksPrefix      = "list_tasks 호출에 실패했습니다: "
	errSSParseProjectsPrefix  = "프로젝트 목록을 해석하지 못했습니다: "
	errSSListProjectsPrefix   = "list_projects_data 호출에 실패했습니다: "
	errSSDataSourceNoURLFmt   = "데이터 소스 %s 에 URL 이 설정되지 않았습니다. 먼저 설정해 주세요"
	errSSDataSourceMissingFmt = "데이터 소스 %s 가 없습니다. 먼저 생성해 주세요"
	// Skill zip archives.
	errSkillZipUnsupported = "지원하지 않는 압축 방식입니다: %s(method %d), 파일 %s. " +
		"「저장(Store)」 또는 「Deflate」 방식으로 다시 압축해 주세요" +
		"(7-Zip·WinRAR 에서는 압축 방식을 Deflate 로 선택하거나, 운영 체제 기본 압축 기능 또는 명령행 zip -r 를 사용하세요)."
	errSkillZipEncrypted = "압축 파일이 암호화되어 있습니다(%s). 암호화하지 않은 zip 파일을 업로드하세요."
	errSkillZipParse     = "압축 파일을 해석하지 못했습니다(zip 형식이어야 합니다): %w"
	// Side questions.
	sideErrAnswerTimeout      = "곁질문 답변이 120초를 초과하여 중지되었습니다."
	sideErrAnswerStopped      = "답변이 중지되었습니다."
	sideErrConcurrencyLimit   = "곁질문 요청이 동시 실행 상한에 도달했습니다. 잠시 후 다시 시도해 주세요."
	sideErrNoSnapshot         = "아직 컨텍스트 스냅샷이 없습니다. 먼저 메인 에이전트를 실행해 주세요."
	sideErrRequestIDReused    = "같은 요청 ID 를 서로 다른 질문에 사용할 수 없습니다."
	sideErrTaskArchiving      = "작업을 보관하거나 삭제하는 중입니다."
	sideErrBadQuestion        = "질문은 1–4000자여야 하며, 유효한 요청 ID 를 함께 보내야 합니다."
	sideErrWorkerDeleted      = "Worker 가 삭제되었습니다."
	sideErrTaskArchived       = "작업이 보관되었거나 삭제되는 중입니다."
	sideErrServiceUnavailable = "곁질문 서비스를 사용할 수 없습니다."
	sideErrModelConfigChanged = "모델 설정이 삭제되었거나 변경되었습니다. 먼저 메인 에이전트를 실행해 컨텍스트를 갱신해 주세요."
	sideErrCtxNotSaved        = "곁질문 컨텍스트가 아직 저장되지 않았습니다. 다시 시도해 주세요."
	// Management API: templates, tools, skills, agents and the database guard.
	errMgmtAPIReturned        = "API 가 %d 를 반환했습니다: %s" // fmt.Sprintf
	errMgmtTmplVarPost        = "}} 는 이 에이전트의 허용 목록에 없습니다"
	errMgmtTmplVarPre         = "변수 {{."
	errMgmtTmplSyntax         = "템플릿 문법 오류: " // err.Error() is appended
	errMgmtNoModelList        = "모델 목록을 가져오지 못했습니다"
	errMgmtParseRespFail      = "응답을 해석하지 못했습니다: " // err.Error() is appended
	errMgmtReqFail            = "요청에 실패했습니다: "     // err.Error() is appended
	errMgmtBuildReqFail       = "요청을 만들지 못했습니다: "  // err.Error() is appended
	errMgmtNoAPIKey           = "API Key 가 제공되지 않았습니다"
	errMgmtLLMRefTimeout      = "LLM 설정 참조가 해제되기를 기다리다 시간이 초과되었습니다. 다시 시도하세요"
	errMgmtLLMRefChanged      = "LLM 설정이 작업이나 대화에서 수정되는 중입니다. 다시 시도하세요"
	errMgmtLLMActiveDelete    = "현재 활성화된 LLM 설정은 삭제할 수 없습니다. 먼저 다른 설정을 활성화하세요"
	errMgmtSkillInstallFail   = "설치에 실패했습니다: " // err.Error() is appended
	errMgmtSkillNoMDAfter     = "압축을 푼 뒤 SKILL.md 가 없습니다"
	errMgmtSkillZipTooLarge   = "압축을 푼 뒤 크기가 너무 큽니다"
	errMgmtSkillFileTooLarge  = "파일이 너무 큽니다: " // path is appended
	errMgmtSkillZipTooMany    = "압축 파일에 파일이 너무 많습니다"
	errMgmtSkillZipBadPath    = "압축 파일에 잘못된 경로가 들어 있습니다 " // entry name, ": " and the reason are appended
	errMgmtSkillExistsPost    = " (덮어쓰려면 확인 후 다시 시도하세요)"
	errMgmtSkillExistsPre     = "이미 존재하는 스킬입니다: "
	errMgmtSkillNamePost      = " (64자 이하, 글자로 시작, 소문자·숫자·하이픈 또는 한글 등 비 ASCII 글자만 쓸 수 있고, 공백·점·경로 구분자는 쓸 수 없습니다)"
	errMgmtSkillNamePre       = "스킬 이름이 올바르지 않습니다(SKILL.md 의 name 필드에서 가져옴): "
	errMgmtSkillReadMDFail    = "SKILL.md 를 읽지 못했습니다: " // err.Error() is appended
	errMgmtSkillNoMDInZip     = "압축 파일 안에서 SKILL.md 를 찾지 못했습니다"
	errMgmtSkillNoFile        = "업로드 파일이 없거나(폼 필드 file) 크기 제한을 초과했습니다"
	errMgmtSkillNameInvalid   = "스킬 이름이 올바르지 않습니다"
	errMgmtToolDiscoverFail   = "도구 발견에 실패했습니다: " // err.Error() is appended
	errMgmtMCPNotFound        = "MCP 를 찾을 수 없습니다"
	errMgmtNotBuiltinTool     = "내장 도구가 아니거나 존재하지 않습니다: "
	errMgmtToolNotFound       = "도구를 찾을 수 없습니다: "
	errMgmtNoBuiltinPrompt    = "이 에이전트에는 내장 기본 프롬프트가 없어 복원할 수 없습니다"
	errMgmtLLMProfileInvalid  = "지정한 LLM 설정이 존재하지 않거나 유효하지 않습니다"
	errMgmtLLMProfileIDFormat = "llm_profile_id 형식이 올바르지 않습니다"
	errMgmtBuiltinNoDelete    = "내장 에이전트는 삭제할 수 없습니다"
	errMgmtBuiltinNoEditMeta  = "내장 에이전트는 이름/설명을 수정할 수 없습니다"
	errMgmtAgentKeyExists     = "이미 존재하는 key 입니다"
	errMgmtNameEmpty          = "이름은 비워 둘 수 없습니다"
	errMgmtAgentKeyFormat     = "key 는 소문자로 시작하고, 소문자·숫자·밑줄만 사용할 수 있습니다"
	errMgmtTaskHasAgents      = "실행 중인 에이전트가 남아 있어 작업 삭제를 취소했습니다"
	errMgmtTaskDeleting       = "작업을 삭제하는 중입니다"
	errMgmtTaskIDInvalid      = "작업 id 가 유효하지 않습니다"
	errMgmtPGUnavailable      = "관리 콘솔 데이터 소스(PostgreSQL)에 연결되어 있지 않습니다"
	// Rule-mode chat fallback status.
	fallbackChatStatus = "(규칙 모드, LLM 미설정) 현재 현황: 자산 %d개, 대기 의도 %d개, 확인된 취약점 %d개.\n사용 가능한 명령: \"의도 ...\"로 의도를 주입하고, \"힌트 ...\"로 플래너에게 힌트를 전달합니다."
	// Task creation and rule-mode fallback replies.
	errLLMProfileNotFound       = "LLM 설정 #%d를 찾을 수 없거나 API Key가 설정되어 있지 않습니다"
	errCreateTaskCompanyLimit   = "연결 기업이 올바르지 않습니다: 유효한 기업은 최대 %d개까지 선택할 수 있습니다"
	errCreateTaskSourceNotFound = "소스 작업 #%d를 찾을 수 없습니다"
	errCreateTaskSourceLimit    = "소스 작업은 최대 %d개까지 연결할 수 있습니다"
	fallbackHintRecorded        = "힌트를 기록했습니다. 플래너가 다음에 읽습니다: "
	fallbackIntentInjected      = "우선순위 높은 의도를 하나 주입했습니다: "
	// Web search probe, custom tools and category batch.
	errWebSearchProbeNoResults  = "검색 결과가 0건입니다(요청이 제한되었거나 프록시가 연결되지 않았을 수 있습니다)"
	errLLMTestNoAPIKey          = "API Key가 제공되지 않았습니다"
	errCustomUnknownKindFmt     = "알 수 없는 도구 유형입니다: %s"
	errTaskCategoryBatchSizeFmt = "task_ids 개수는 1~%d개여야 합니다"
	// Chat readiness, task-deletion guards, notify, python and asset store.
	errChatLLMNotReady           = "LLM이 준비되지 않아 대화할 수 없습니다: 시스템 → LLM 설정에 사용할 수 있고 활성화된 설정이 있는지 확인해 주세요"
	errChatNoActiveLLMProfile    = "활성화된 LLM 설정이 없습니다: 시스템 → LLM 설정에서 하나를 활성화하거나, 이 대화에서 사용할 설정을 지정해 주세요"
	errChatNoLLMProfile          = "아직 LLM 설정이 없습니다: 시스템 → LLM 설정에서 설정을 하나 추가해 주세요"
	errMainAgentBusy             = "메인 에이전트가 이전 메시지를 처리하는 중입니다. 잠시 후 다시 시도해 주세요"
	errTaskDeletingNewMessage    = "작업을 삭제하는 중이라 새 메시지를 보낼 수 없습니다"
	errTaskDeletingNewSession    = "작업을 삭제하는 중이라 새 세션을 만들 수 없습니다"
	errNotifyDigestRange         = "요약 주기는 1~1440분 사이여야 합니다"
	errNotifyBaseURLScheme       = "링크 기준 주소는 http:// 또는 https://로 시작해야 합니다"
	errPythonNotDetected         = "python을 찾을 수 없습니다(python3·python 모두 PATH에 없습니다)"
	errAssetStoreDisabled        = "자산 저장소가 활성화되어 있지 않습니다"
	errLLMProfileInvalid         = "LLM 설정 id가 올바르지 않거나 중복되었습니다"
	errCreateTaskCompanyInvalid  = "연결 기업을 찾을 수 없거나 올바르지 않습니다"
	errCreateTaskCategoryInvalid = "작업 분류를 찾을 수 없거나 올바르지 않습니다"
	errCreateTaskInterceptRules  = "작업 수준 가로채기 규칙이 올바르지 않습니다: "
	errCreateTaskSourceInvalid   = "소스 작업 id가 올바르지 않거나 중복되었습니다"
	errIntentNotRerunnable       = "재실행할 수 있는 상태가 아닙니다(blocked·exhausted·stopped 만 재실행할 수 있습니다)"
	errTaskDeletingIntentRerun   = "작업을 삭제하는 중이라 의도를 재실행할 수 없습니다"
	errTaskDeletingIntentControl = "작업을 삭제하는 중이라 의도를 제어할 수 없습니다"
	// Queue and round summaries.
	queuedConcurrencyLimitSummaryFmt = "대기열 등록: 동시 실행 상한 %d개에 도달해, 빈자리가 나면 자동으로 시작합니다"
	timeoutFinalRoundSummaryFmt      = "작업 시간 초과 마무리·최종 판정(%d차)"
	plannerRoundSummaryFmt           = "%d차 계획 수립"
	queuedFIFOSummary                = "대기열 등록: 먼저 대기 중인 작업이 있어, FIFO 순서대로 자동으로 시작합니다"
	queuedNoLLMSummary               = "대기열 등록: 현재 실행 가능한 LLM 설정이 없어, 설정이 복구되면 자동으로 시작합니다"
	goalBreakdownRound0Summary       = "0차 목표 분해"
	goallessTaskDoneSummary          = "모든 목표를 달성했고 직접 투입한 의도의 실행도 끝나, 작업을 종료합니다"
	// Built-in reporter agent.
	reporterAgentDescription = "취약점 상세 보고서 작성: 취약점을 발견하면 자동으로 트리거되어, 증거와 실행 과정을 조회한 뒤 Markdown 보고서를 작성해 해당 취약점에 기록합니다."
	reporterAgentName        = "보고서 작성"
	// Output language and notification settings.
	errOutputLanguageInvalid = "지원하지 않는 언어입니다(en·ko·zh·es·ja 중 하나여야 합니다)"
	notifyTestSummary        = "KUDETA 알림 채널 테스트 메시지입니다. 이 메시지를 받으셨다면 채널 설정이 정상입니다."
	notifyTestClass          = "연결 테스트"
	notifyTestName           = "테스트 메시지 · 채널 설정 정상"
	notifyErrChannelNotFound = "알림 채널을 찾을 수 없습니다"
	notifyErrDeliveryID      = "전송 id 가 올바르지 않습니다"
	notifyErrKindUnregFmt    = "채널 유형 %q 는 등록되어 있지 않습니다"
	notifyErrChannelID       = "채널 id 가 올바르지 않습니다"
	notifyErrRateNegative    = "전송 제한 값은 음수일 수 없습니다"
	notifyErrModeInvalid     = "발송 모드가 올바르지 않습니다. 가능한 값: realtime / digest"
	notifyErrNameEmpty       = "채널 이름은 비워 둘 수 없습니다"
	notifyErrNameMissing     = "채널 이름을 입력하세요"
	notifyErrKindInvalidFmt  = "채널 유형이 올바르지 않습니다. 가능한 값: %s"
	notifyErrBadJSON         = "요청 본문이 올바른 JSON 형식이 아닙니다: "
	// Notification delivery.
	errDeliveryBatchAllUnparseable     = "요약 배치의 전달 %d건을 모두 해석하지 못했습니다"
	errDeliverySnapshotParse           = "전달 항목 #%d 의 이벤트 스냅샷을 해석하지 못했습니다: %w"
	errDeliverySnapshotEmpty           = "전달 항목 #%d 의 이벤트 스냅샷이 비어 있습니다"
	errDeliveryRetryExhausted          = "%d회 재시도 후에도 실패했습니다: %s"
	errDeliveryNoDeliveredCount        = "채널이 전송 건수를 보고하지 않았습니다(delivered=%d)"
	errDeliveryChannelLengthCapped     = "이 메시지가 채널 길이 상한에 도달해 앞의 %d건만 전송했고, 나머지는 다음 배치로 미룹니다"
	errDeliverySnapshotUnrenderable    = "이벤트 스냅샷을 해석하지 못해 이 취약점을 메시지로 만들지 못했습니다"
	errDeliveryChannelKindUnregistered = "등록되지 않은 채널 유형입니다: %q"
	// MCP transports.
	errMCPUnknownTransportFmt = "알 수 없는 전송 방식입니다: %q"
	errMCPSSENoURL            = "sse 전송 방식에 URL 이 없습니다"
	errMCPHTTPNoURL           = "http 전송 방식에 URL 이 없습니다"
	errMCPStdioNoCommand      = "stdio 전송 방식에 명령이 없습니다"
	// Intent messaging and its task-state guards.
	// Goal operations.
	errGoalResumeNotPaused    = "일시정지된 작업만 재개할 수 있습니다"
	errGoalResumeTerminal     = "종료된 작업은 재개할 수 없습니다"
	errGoalReadAfterEdit      = "목표를 수정한 뒤 읽지 못했습니다"
	errGoalReadAfterAdd       = "목표를 저장한 뒤 읽지 못했습니다"
	errGoalNotFound           = "목표를 찾을 수 없습니다"
	errGoalTextEmpty          = "목표 내용은 비워 둘 수 없습니다"
	errGoalTaskDeletingDelete = "작업을 삭제하는 중이라 목표를 삭제할 수 없습니다"
	errGoalTaskDeletingEdit   = "작업을 삭제하는 중이라 목표를 수정할 수 없습니다"
	errGoalTaskDeletingAdd    = "작업을 삭제하는 중이라 목표를 추가할 수 없습니다"
	// Findings: traffic bindings and retests.
	auditFindingFollowUpSummary         = "사용자가 제출한 취약점 심화 익스플로잇 의도"
	errFindingTrafficBindingIDsRequired = "binding_ids 는 필수입니다"
	errFindingTrafficVersionRequired    = "version 과 유효한 요청 본문은 필수입니다"
	errFindingTrafficSelectRequired     = "트래픽을 선택하세요"
	errFindingTrafficInheritedReadonly  = "상속된 취약점은 읽기 전용이라 출처 작업에서 수정해야 합니다"
	errFindingRetestServiceStopping     = "서비스가 종료 중입니다"
	errFindingRetestToolRequired        = "재검증 에이전트에 도구를 활성화하고 연결하세요: "
	errFindingRetestAgentMissing        = "취약점 재검증 에이전트가 없거나 비활성화되어 있습니다. 에이전트 관리에서 retester 를 설정하세요"
	errFindingRetestNotesTooLong        = "재검증 보충 설명은 최대 4000자까지 입력할 수 있습니다"
	// Asset requirement.
	errAssetIDRequired = "asset_id가 필요합니다"
	// Worker-side control conflict and wait messages.
	errIntentCtrlStateConflictFmt = "%w: 의도가 더 이상 paused 상태가 아닙니다"
	errDetachedWorkerNotReady     = "Worker 가 아직 준비되지 않았습니다"
	errWorkControlWaitFmt         = "의도 %d 의 %s 마무리를 기다리는 중 오류가 발생했습니다: %w"
	errWorkControlBusyFmt         = "%w: 의도 %d 에 대해 이미 %s 제어가 진행 중입니다"
	// Custom tool validation.
	errCustomToolUnknownKindPrefix  = "알 수 없는 도구 유형입니다: "
	errCustomToolShellNoExec        = "shell 유형 도구는 bash 환경 선언이므로 실행할 내용이 없습니다"
	errCustomToolBadBody            = "요청 본문이 올바르지 않습니다"
	errCustomToolEditCustomOnly     = "사용자 지정 도구만 편집할 수 있습니다"
	errCustomToolKeyExists          = "이미 존재하는 key입니다(내장 또는 사용자 지정 도구)"
	errCustomToolHTTPSchemaRequired = "http 도구에는 매개변수 JSON Schema를 반드시 지정해야 합니다(비워 둘 수 없습니다)"
	errCustomToolKindInvalid        = "kind 값은 command, script, http, shell 중 하나여야 합니다"
	errCustomToolKeyFormat          = "key는 소문자로 시작하고 소문자·숫자·밑줄만 사용할 수 있습니다"
	// Conversations: retest status, titles and validation.
	convRetestStoppedOrClosed  = "재검증이 중지되었거나 서비스가 종료되었습니다"
	convRetestStatusReadFailed = "재검증 상태를 읽지 못했습니다. 다시 시작해 주세요"
	convRetestFailedToStart    = "재검증을 시작하지 못했습니다"
	convAttachmentTitle        = "첨부 메시지"
	convDefaultTitle           = "새 대화"
	convErrBusy                = "이 대화가 이전 메시지를 처리하고 있습니다. 잠시 기다려 주세요"
	convErrMessageEmpty        = "메시지는 비어 있을 수 없습니다"
	convErrIDsCount            = "ids 개수는 1에서 %d 사이여야 합니다"
	convErrBadConvID           = "대화 id 가 올바르지 않습니다"
	convErrTitleEmpty          = "제목은 비어 있을 수 없습니다"
	convErrTitleOrPinned       = "title 또는 pinned 중 하나 이상을 제공해야 합니다"
	convErrTitleTooLong        = "제목은 최대 %d자까지 입력할 수 있습니다"
	convErrLLMProfile          = "지정한 LLM 설정이 존재하지 않거나 API Key 가 설정되지 않았습니다"
	convErrAgentNotFound       = "에이전트를 찾을 수 없습니다"
	convErrAgentKeyTooLong     = "agent_key 는 최대 %d자까지 입력할 수 있습니다"
	convErrAgentKeyEmpty       = "agent_key 는 비어 있을 수 없습니다"
	convErrRequestTooLarge     = "요청 본문이 너무 큽니다"
	// Constraints.
	errConstraintKindInvalid        = "kind 값은 allow 또는 deny 중 하나여야 합니다"
	errConstraintTextEmpty          = "제약 내용은 비워 둘 수 없습니다"
	errConstraintTaskDeletingDelete = "작업을 삭제하는 중이라 제약을 삭제할 수 없습니다"
	errConstraintTaskDeletingEdit   = "작업을 삭제하는 중이라 제약을 수정할 수 없습니다"
	errConstraintTaskDeletingAdd    = "작업을 삭제하는 중이라 제약을 추가할 수 없습니다"
	// Chat uploads and citations.
	errChatUploadSaveFailed   = "저장하지 못했습니다: "
	errChatUploadNoFile       = "업로드할 파일이 없습니다(폼 필드 file)"
	errChatUploadParse        = "업로드를 해석하지 못했거나 크기 제한을 초과했습니다: "
	errChatUploadMkdir        = "디렉터리를 만들지 못했습니다: "
	errChatUploadTaskDeleting = "작업을 삭제하는 중이라 첨부 파일을 업로드할 수 없습니다"
	errChatUploadBadID        = "잘못된 id입니다"
	errChatUploadScopeInvalid = "scope 값은 task, session, staging 중 하나여야 합니다"
	errChatMentionNotFoundFmt = "인용한 %s #%d 레코드가 존재하지 않거나 유형이 일치하지 않습니다. 제거한 뒤 다시 선택해 주세요"
	errChatMentionTooLarge    = "인용한 내용이 너무 큽니다. 인용 레코드를 줄인 뒤 다시 시도해 주세요"
	errChatMentionDataUnavail = "인용 데이터를 현재 사용할 수 없습니다"
	errChatMentionBadSearch   = "인용 유형이 올바르지 않거나 검색어가 200자를 초과했습니다"
	errChatMentionTooMany     = "메시지 한 건에는 레코드를 최대 10개까지 인용할 수 있습니다"
	errChatMentionBadID       = "인용 ID 가 올바르지 않습니다. 다시 선택해 주세요"
	// Task asset provenance.
	taskAssetSourceTaskSummary  = "작업 설명 또는 목표로 초기화"
	taskAssetSourceAPISummary   = "자산 API 로 등록"
	errCompanyNameConflict      = "이미 존재하는 회사 이름입니다"
	errTaskAssetRequestTooLarge = "요청 본문이 너무 큽니다"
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
	return "(" + label + "오류: " + errMsg + ")"
}

// fallbackCommand splits a rule-mode chat line into a command and its argument.
// The two verbs are recognized with a Chinese, Korean or ASCII (case-insensitive)
// prefix; the remainder is trimmed. An unrecognized line yields no command and
// the trimmed line as text.
func fallbackCommand(msg string) (cmd, text string) {
	m := strings.TrimSpace(msg)
	lower := strings.ToLower(m)
	switch {
	case strings.HasPrefix(m, "意图") || strings.HasPrefix(m, "의도") || strings.HasPrefix(lower, "intent"):
		return "intent", strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(m, "意图"), "의도"), "intent"))
	case strings.HasPrefix(m, "提示") || strings.HasPrefix(m, "힌트") || strings.HasPrefix(lower, "hint"):
		return "hint", strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(m, "提示"), "힌트"), "hint"))
	default:
		return "", m
	}
}
