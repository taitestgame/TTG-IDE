export namespace agent {
	
	export class ApprovalBinding {
	    grantId?: string;
	    scopeDigest?: string;
	    expiresAt?: time.Time;
	    revoked?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new ApprovalBinding(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.grantId = source["grantId"];
	        this.scopeDigest = source["scopeDigest"];
	        this.expiresAt = this.convertValues(source["expiresAt"], time.Time);
	        this.revoked = source["revoked"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class BaselineReference {
	    root: string;
	    commit: string;
	    tree: string;
	    fingerprint: string;
	
	    static createFrom(source: any = {}) {
	        return new BaselineReference(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.root = source["root"];
	        this.commit = source["commit"];
	        this.tree = source["tree"];
	        this.fingerprint = source["fingerprint"];
	    }
	}
	export class Checkpoint {
	    id: string;
	    sessionId: string;
	    description: string;
	    files: string[];
	    modifiedFiles?: string[];
	    createdFiles?: string[];
	    createdAt: time.Time;
	
	    static createFrom(source: any = {}) {
	        return new Checkpoint(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.sessionId = source["sessionId"];
	        this.description = source["description"];
	        this.files = source["files"];
	        this.modifiedFiles = source["modifiedFiles"];
	        this.createdFiles = source["createdFiles"];
	        this.createdAt = this.convertValues(source["createdAt"], time.Time);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class CompletionContract {
	    outcome: string;
	    verification: string;
	    constraints: string;
	    boundaries: string;
	    stop_when: string;
	    expectation?: string;
	    required_capabilities?: string[];
	    target_files?: string[];
	    expected_deliverables?: string[];
	    requires_action?: boolean;
	    requires_state_mutation?: boolean;
	    requires_deliverable_artifact?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new CompletionContract(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.outcome = source["outcome"];
	        this.verification = source["verification"];
	        this.constraints = source["constraints"];
	        this.boundaries = source["boundaries"];
	        this.stop_when = source["stop_when"];
	        this.expectation = source["expectation"];
	        this.required_capabilities = source["required_capabilities"];
	        this.target_files = source["target_files"];
	        this.expected_deliverables = source["expected_deliverables"];
	        this.requires_action = source["requires_action"];
	        this.requires_state_mutation = source["requires_state_mutation"];
	        this.requires_deliverable_artifact = source["requires_deliverable_artifact"];
	    }
	}
	export class CompletionVerdict {
	    accepted: boolean;
	    toolExecutionSuccess: boolean;
	    evidenceRetrievalSuccess: boolean;
	    constraintSatisfaction: string;
	    executionEvidenceVerified: boolean;
	    processExecutionVerified?: boolean;
	    workspaceChangesReconciled?: boolean;
	    executionBoundaryVerified?: boolean;
	    externalSideEffectsUnknown?: boolean;
	    mandatoryTestOraclePassed?: boolean;
	    commandOracleVerified?: boolean;
	    filePostconditionVerified?: boolean;
	    semanticQuality: string;
	    verificationCoverage: string;
	    unknownOutcome?: boolean;
	    reason: string;
	    verifiedPredicates?: string[];
	
	    static createFrom(source: any = {}) {
	        return new CompletionVerdict(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.accepted = source["accepted"];
	        this.toolExecutionSuccess = source["toolExecutionSuccess"];
	        this.evidenceRetrievalSuccess = source["evidenceRetrievalSuccess"];
	        this.constraintSatisfaction = source["constraintSatisfaction"];
	        this.executionEvidenceVerified = source["executionEvidenceVerified"];
	        this.processExecutionVerified = source["processExecutionVerified"];
	        this.workspaceChangesReconciled = source["workspaceChangesReconciled"];
	        this.executionBoundaryVerified = source["executionBoundaryVerified"];
	        this.externalSideEffectsUnknown = source["externalSideEffectsUnknown"];
	        this.mandatoryTestOraclePassed = source["mandatoryTestOraclePassed"];
	        this.commandOracleVerified = source["commandOracleVerified"];
	        this.filePostconditionVerified = source["filePostconditionVerified"];
	        this.semanticQuality = source["semanticQuality"];
	        this.verificationCoverage = source["verificationCoverage"];
	        this.unknownOutcome = source["unknownOutcome"];
	        this.reason = source["reason"];
	        this.verifiedPredicates = source["verifiedPredicates"];
	    }
	}
	export class EditorBuffer {
	    token: string;
	    path: string;
	    version: string;
	    content: string;
	    dirty: boolean;
	    namespace: string;
	
	    static createFrom(source: any = {}) {
	        return new EditorBuffer(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.token = source["token"];
	        this.path = source["path"];
	        this.version = source["version"];
	        this.content = source["content"];
	        this.dirty = source["dirty"];
	        this.namespace = source["namespace"];
	    }
	}
	export class ExecutionReceipt {
	    outcome?: string;
	    operation?: capabilities.OperationExecutionMeta;
	    evidence?: capabilities.EvidenceRecord[];
	    callId: string;
	    toolId: string;
	    canonicalId: string;
	    effects: string[];
	    arguments?: Record<string, any>;
	    success: boolean;
	    verified: boolean;
	    targetObject?: string;
	    workspaceRoot?: string;
	    canonicalTarget?: string;
	    artifactDomain?: string;
	    sessionId?: string;
	    rootTaskId?: string;
	    childTaskId?: string;
	    operationId?: string;
	    postimageSha256?: string;
	    authoritativeVerdicts?: capabilities.AuthoritativeVerdictEvidence[];
	    metadata?: Record<string, string>;
	    error?: string;
	
	    static createFrom(source: any = {}) {
	        return new ExecutionReceipt(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.outcome = source["outcome"];
	        this.operation = this.convertValues(source["operation"], capabilities.OperationExecutionMeta);
	        this.evidence = this.convertValues(source["evidence"], capabilities.EvidenceRecord);
	        this.callId = source["callId"];
	        this.toolId = source["toolId"];
	        this.canonicalId = source["canonicalId"];
	        this.effects = source["effects"];
	        this.arguments = source["arguments"];
	        this.success = source["success"];
	        this.verified = source["verified"];
	        this.targetObject = source["targetObject"];
	        this.workspaceRoot = source["workspaceRoot"];
	        this.canonicalTarget = source["canonicalTarget"];
	        this.artifactDomain = source["artifactDomain"];
	        this.sessionId = source["sessionId"];
	        this.rootTaskId = source["rootTaskId"];
	        this.childTaskId = source["childTaskId"];
	        this.operationId = source["operationId"];
	        this.postimageSha256 = source["postimageSha256"];
	        this.authoritativeVerdicts = this.convertValues(source["authoritativeVerdicts"], capabilities.AuthoritativeVerdictEvidence);
	        this.metadata = source["metadata"];
	        this.error = source["error"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class FileConflict {
	    code: string;
	    path: string;
	    expected?: string;
	    actual?: string;
	
	    static createFrom(source: any = {}) {
	        return new FileConflict(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.code = source["code"];
	        this.path = source["path"];
	        this.expected = source["expected"];
	        this.actual = source["actual"];
	    }
	}
	export class HostAuthoritativeMetricRow {
	    subject: string;
	    baselineLabel?: string;
	    latencyBaselineNs?: number;
	    latencyCandidateNs?: number;
	    observedSpeedupX?: number;
	    statisticallyVerified: boolean;
	    bytesPerOpBaseline?: number;
	    bytesPerOpCandidate?: number;
	    bytesPerOpRatio?: number;
	    allocsPerOpBaseline?: number;
	    allocsPerOpCandidate?: number;
	    allocsPerOpRatio?: number;
	    baselineCV?: number;
	    candidateCV?: number;
	
	    static createFrom(source: any = {}) {
	        return new HostAuthoritativeMetricRow(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.subject = source["subject"];
	        this.baselineLabel = source["baselineLabel"];
	        this.latencyBaselineNs = source["latencyBaselineNs"];
	        this.latencyCandidateNs = source["latencyCandidateNs"];
	        this.observedSpeedupX = source["observedSpeedupX"];
	        this.statisticallyVerified = source["statisticallyVerified"];
	        this.bytesPerOpBaseline = source["bytesPerOpBaseline"];
	        this.bytesPerOpCandidate = source["bytesPerOpCandidate"];
	        this.bytesPerOpRatio = source["bytesPerOpRatio"];
	        this.allocsPerOpBaseline = source["allocsPerOpBaseline"];
	        this.allocsPerOpCandidate = source["allocsPerOpCandidate"];
	        this.allocsPerOpRatio = source["allocsPerOpRatio"];
	        this.baselineCV = source["baselineCV"];
	        this.candidateCV = source["candidateCV"];
	    }
	}
	export class HostAuthoritativeFinding {
	    subjectId: string;
	    evidenceId: string;
	    sourceKind?: string;
	    receiptCallId: string;
	    receiptOperationId?: string;
	    receiptCanonicalTool?: string;
	    receiptVerified: boolean;
	    receiptResultSha256?: string;
	    hostVerdictKind: string;
	    hostVerdictLabel: string;
	    proposedStatusLabel?: string;
	    statusDiverges?: boolean;
	    statisticalLimitations?: string;
	    metrics?: HostAuthoritativeMetricRow[];
	    stale?: boolean;
	    staleReason?: string;
	    supersededByCallId?: string;
	
	    static createFrom(source: any = {}) {
	        return new HostAuthoritativeFinding(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.subjectId = source["subjectId"];
	        this.evidenceId = source["evidenceId"];
	        this.sourceKind = source["sourceKind"];
	        this.receiptCallId = source["receiptCallId"];
	        this.receiptOperationId = source["receiptOperationId"];
	        this.receiptCanonicalTool = source["receiptCanonicalTool"];
	        this.receiptVerified = source["receiptVerified"];
	        this.receiptResultSha256 = source["receiptResultSha256"];
	        this.hostVerdictKind = source["hostVerdictKind"];
	        this.hostVerdictLabel = source["hostVerdictLabel"];
	        this.proposedStatusLabel = source["proposedStatusLabel"];
	        this.statusDiverges = source["statusDiverges"];
	        this.statisticalLimitations = source["statisticalLimitations"];
	        this.metrics = this.convertValues(source["metrics"], HostAuthoritativeMetricRow);
	        this.stale = source["stale"];
	        this.staleReason = source["staleReason"];
	        this.supersededByCallId = source["supersededByCallId"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class HostAuthoritativeReport {
	    hostRendered: boolean;
	    aiInterpretationVerified: boolean;
	    regexSemanticGuarantee: boolean;
	    language: string;
	    authoritativeBindingOk: boolean;
	    hasMixedVerdicts?: boolean;
	    hasStaleEvidence?: boolean;
	    hasMissingVerdict?: boolean;
	    freshFindingCount: number;
	    staleFindingCount?: number;
	    structuralErrors?: string[];
	    findings: HostAuthoritativeFinding[];
	    renderedVerifiedSection: string;
	    unverifiedAiInterpretation?: string;
	    composedFinalAnswer: string;
	
	    static createFrom(source: any = {}) {
	        return new HostAuthoritativeReport(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.hostRendered = source["hostRendered"];
	        this.aiInterpretationVerified = source["aiInterpretationVerified"];
	        this.regexSemanticGuarantee = source["regexSemanticGuarantee"];
	        this.language = source["language"];
	        this.authoritativeBindingOk = source["authoritativeBindingOk"];
	        this.hasMixedVerdicts = source["hasMixedVerdicts"];
	        this.hasStaleEvidence = source["hasStaleEvidence"];
	        this.hasMissingVerdict = source["hasMissingVerdict"];
	        this.freshFindingCount = source["freshFindingCount"];
	        this.staleFindingCount = source["staleFindingCount"];
	        this.structuralErrors = source["structuralErrors"];
	        this.findings = this.convertValues(source["findings"], HostAuthoritativeFinding);
	        this.renderedVerifiedSection = source["renderedVerifiedSection"];
	        this.unverifiedAiInterpretation = source["unverifiedAiInterpretation"];
	        this.composedFinalAnswer = source["composedFinalAnswer"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class HostStructuredEvidenceRecord {
	    identity?: string;
	    url?: string;
	    created_at?: string;
	    updated_at?: string;
	    published_at?: string;
	    description?: string;
	    source_url?: string;
	    receipt_call_id?: string;
	    canonical_tool?: string;
	
	    static createFrom(source: any = {}) {
	        return new HostStructuredEvidenceRecord(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.identity = source["identity"];
	        this.url = source["url"];
	        this.created_at = source["created_at"];
	        this.updated_at = source["updated_at"];
	        this.published_at = source["published_at"];
	        this.description = source["description"];
	        this.source_url = source["source_url"];
	        this.receipt_call_id = source["receipt_call_id"];
	        this.canonical_tool = source["canonical_tool"];
	    }
	}
	export class HostStructuredEvidenceLedger {
	    hostObserved: boolean;
	    searchRequestedCount?: number;
	    searchRetrievedCount?: number;
	    searchVerifiedMatchedCount?: number;
	    searchUnverifiedCount?: number;
	    searchTimeRange?: string;
	    fetchCalls?: number;
	    fetchTruncatedCalls?: number;
	    fetchItemsReceivedTotal?: number;
	    fetchItemsDeliveredTotal?: number;
	    nextOffsetHint?: number;
	    lastTruncatedFetchUrl?: string;
	    anyTruncatedShortfall?: boolean;
	    uniqueVerifiedRecords: number;
	    records?: HostStructuredEvidenceRecord[];
	
	    static createFrom(source: any = {}) {
	        return new HostStructuredEvidenceLedger(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.hostObserved = source["hostObserved"];
	        this.searchRequestedCount = source["searchRequestedCount"];
	        this.searchRetrievedCount = source["searchRetrievedCount"];
	        this.searchVerifiedMatchedCount = source["searchVerifiedMatchedCount"];
	        this.searchUnverifiedCount = source["searchUnverifiedCount"];
	        this.searchTimeRange = source["searchTimeRange"];
	        this.fetchCalls = source["fetchCalls"];
	        this.fetchTruncatedCalls = source["fetchTruncatedCalls"];
	        this.fetchItemsReceivedTotal = source["fetchItemsReceivedTotal"];
	        this.fetchItemsDeliveredTotal = source["fetchItemsDeliveredTotal"];
	        this.nextOffsetHint = source["nextOffsetHint"];
	        this.lastTruncatedFetchUrl = source["lastTruncatedFetchUrl"];
	        this.anyTruncatedShortfall = source["anyTruncatedShortfall"];
	        this.uniqueVerifiedRecords = source["uniqueVerifiedRecords"];
	        this.records = this.convertValues(source["records"], HostStructuredEvidenceRecord);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class RuntimeTimeoutPolicy {
	    headerSeconds?: number;
	    firstDataSeconds?: number;
	    requestSeconds?: number;
	    taskSeconds?: number;
	    readToolSeconds?: number;
	    writeToolSeconds?: number;
	    externalToolSeconds?: number;
	
	    static createFrom(source: any = {}) {
	        return new RuntimeTimeoutPolicy(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.headerSeconds = source["headerSeconds"];
	        this.firstDataSeconds = source["firstDataSeconds"];
	        this.requestSeconds = source["requestSeconds"];
	        this.taskSeconds = source["taskSeconds"];
	        this.readToolSeconds = source["readToolSeconds"];
	        this.writeToolSeconds = source["writeToolSeconds"];
	        this.externalToolSeconds = source["externalToolSeconds"];
	    }
	}
	export class MultiAIConfig {
	    id: string;
	    name: string;
	    baseUrl: string;
	    apiKey: string;
	    model: string;
	    providerId?: string;
	    providerName?: string;
	    contextWindow?: number;
	    maxOutputTokens?: number;
	    supportsVision?: boolean;
	    timeouts?: RuntimeTimeoutPolicy;
	    toolTransport?: string;
	    localOnly?: boolean;
	    allowedRedirectHosts?: string[];
	    quotaGroup?: string;
	    quotaScopeMode?: string;
	    assistantPromptProfile?: string;
	
	    static createFrom(source: any = {}) {
	        return new MultiAIConfig(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.baseUrl = source["baseUrl"];
	        this.apiKey = source["apiKey"];
	        this.model = source["model"];
	        this.providerId = source["providerId"];
	        this.providerName = source["providerName"];
	        this.contextWindow = source["contextWindow"];
	        this.maxOutputTokens = source["maxOutputTokens"];
	        this.supportsVision = source["supportsVision"];
	        this.timeouts = this.convertValues(source["timeouts"], RuntimeTimeoutPolicy);
	        this.toolTransport = source["toolTransport"];
	        this.localOnly = source["localOnly"];
	        this.allowedRedirectHosts = source["allowedRedirectHosts"];
	        this.quotaGroup = source["quotaGroup"];
	        this.quotaScopeMode = source["quotaScopeMode"];
	        this.assistantPromptProfile = source["assistantPromptProfile"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ToolCall {
	    id: string;
	    name: string;
	    toolAction?: string;
	    toolSummary?: string;
	    arguments: Record<string, any>;
	    extra_content?: any;
	    result?: string;
	    isError?: boolean;
	    durationMs?: number;
	    receipt?: ExecutionReceipt;
	
	    static createFrom(source: any = {}) {
	        return new ToolCall(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.toolAction = source["toolAction"];
	        this.toolSummary = source["toolSummary"];
	        this.arguments = source["arguments"];
	        this.extra_content = source["extra_content"];
	        this.result = source["result"];
	        this.isError = source["isError"];
	        this.durationMs = source["durationMs"];
	        this.receipt = this.convertValues(source["receipt"], ExecutionReceipt);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class PlanStep {
	    id: number;
	    title?: string;
	    description: string;
	    files?: string[];
	    verification?: string;
	    status: string;
	    tool?: string;
	    input?: any;
	    result?: string;
	    error?: string;
	
	    static createFrom(source: any = {}) {
	        return new PlanStep(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.title = source["title"];
	        this.description = source["description"];
	        this.files = source["files"];
	        this.verification = source["verification"];
	        this.status = source["status"];
	        this.tool = source["tool"];
	        this.input = source["input"];
	        this.result = source["result"];
	        this.error = source["error"];
	    }
	}
	export class Plan {
	    id: string;
	    goal: string;
	    summary?: string;
	    assumptions?: string[];
	    acceptanceCriteria?: string[];
	    steps: PlanStep[];
	    currentStep: number;
	    approvalStatus?: string;
	    approvedAt?: time.Time;
	    checkpointId?: string;
	    answer?: string;
	    thinking?: string;
	    toolCalls?: ToolCall[];
	    taskStatus?: string;
	    stopReason?: string;
	    taskCompleted: boolean;
	    executionEvidenceVerified?: boolean;
	    semanticQuality?: string;
	    verificationCoverage?: string;
	    unknownOutcome?: boolean;
	    completionContract?: CompletionContract;
	    completionVerdict?: CompletionVerdict;
	    authoritativeReport?: HostAuthoritativeReport;
	    structuredEvidence?: HostStructuredEvidenceLedger;
	    reasoningTelemetry?: Record<string, any>;
	    artifacts?: string[];
	    createdAt: time.Time;
	
	    static createFrom(source: any = {}) {
	        return new Plan(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.goal = source["goal"];
	        this.summary = source["summary"];
	        this.assumptions = source["assumptions"];
	        this.acceptanceCriteria = source["acceptanceCriteria"];
	        this.steps = this.convertValues(source["steps"], PlanStep);
	        this.currentStep = source["currentStep"];
	        this.approvalStatus = source["approvalStatus"];
	        this.approvedAt = this.convertValues(source["approvedAt"], time.Time);
	        this.checkpointId = source["checkpointId"];
	        this.answer = source["answer"];
	        this.thinking = source["thinking"];
	        this.toolCalls = this.convertValues(source["toolCalls"], ToolCall);
	        this.taskStatus = source["taskStatus"];
	        this.stopReason = source["stopReason"];
	        this.taskCompleted = source["taskCompleted"];
	        this.executionEvidenceVerified = source["executionEvidenceVerified"];
	        this.semanticQuality = source["semanticQuality"];
	        this.verificationCoverage = source["verificationCoverage"];
	        this.unknownOutcome = source["unknownOutcome"];
	        this.completionContract = this.convertValues(source["completionContract"], CompletionContract);
	        this.completionVerdict = this.convertValues(source["completionVerdict"], CompletionVerdict);
	        this.authoritativeReport = this.convertValues(source["authoritativeReport"], HostAuthoritativeReport);
	        this.structuredEvidence = this.convertValues(source["structuredEvidence"], HostStructuredEvidenceLedger);
	        this.reasoningTelemetry = source["reasoningTelemetry"];
	        this.artifacts = source["artifacts"];
	        this.createdAt = this.convertValues(source["createdAt"], time.Time);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class MultiAIResult {
	    modelId: string;
	    selectionId: string;
	    modelName: string;
	    sandboxDir: string;
	    answer: string;
	    plan?: Plan;
	    diff?: string;
	    durationMs: number;
	    status: string;
	    error?: string;
	    filesEdited?: string[];
	    filesDeleted?: string[];
	
	    static createFrom(source: any = {}) {
	        return new MultiAIResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.modelId = source["modelId"];
	        this.selectionId = source["selectionId"];
	        this.modelName = source["modelName"];
	        this.sandboxDir = source["sandboxDir"];
	        this.answer = source["answer"];
	        this.plan = this.convertValues(source["plan"], Plan);
	        this.diff = source["diff"];
	        this.durationMs = source["durationMs"];
	        this.status = source["status"];
	        this.error = source["error"];
	        this.filesEdited = source["filesEdited"];
	        this.filesDeleted = source["filesDeleted"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class MultiAISession {
	    sessionId: string;
	    prompt: string;
	    verifyCmd?: string;
	    createdAt: time.Time;
	    results: MultiAIResult[];
	    selectedId?: string;
	
	    static createFrom(source: any = {}) {
	        return new MultiAISession(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.sessionId = source["sessionId"];
	        this.prompt = source["prompt"];
	        this.verifyCmd = source["verifyCmd"];
	        this.createdAt = this.convertValues(source["createdAt"], time.Time);
	        this.results = this.convertValues(source["results"], MultiAIResult);
	        this.selectedId = source["selectedId"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	export class TaskJournalEntry {
	    seq: number;
	    timestamp: time.Time;
	    event: string;
	    fencingToken: number;
	    operationId?: string;
	    stepId?: string;
	    pid?: number;
	    detail?: string;
	
	    static createFrom(source: any = {}) {
	        return new TaskJournalEntry(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.seq = source["seq"];
	        this.timestamp = this.convertValues(source["timestamp"], time.Time);
	        this.event = source["event"];
	        this.fencingToken = source["fencingToken"];
	        this.operationId = source["operationId"];
	        this.stepId = source["stepId"];
	        this.pid = source["pid"];
	        this.detail = source["detail"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class TaskBudgetState {
	    maxTokens?: number;
	    usedTokens?: number;
	    reservedTokens?: number;
	    maxRequests?: number;
	    usedRequests?: number;
	    reservedRequests?: number;
	    maxCostUsd?: number;
	    usedCostUsd?: number;
	    reservedCostUsd?: number;
	    unknownUsagePending?: boolean;
	    exhausted?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new TaskBudgetState(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.maxTokens = source["maxTokens"];
	        this.usedTokens = source["usedTokens"];
	        this.reservedTokens = source["reservedTokens"];
	        this.maxRequests = source["maxRequests"];
	        this.usedRequests = source["usedRequests"];
	        this.reservedRequests = source["reservedRequests"];
	        this.maxCostUsd = source["maxCostUsd"];
	        this.usedCostUsd = source["usedCostUsd"];
	        this.reservedCostUsd = source["reservedCostUsd"];
	        this.unknownUsagePending = source["unknownUsagePending"];
	        this.exhausted = source["exhausted"];
	    }
	}
	export class TaskPermissionScope {
	    permissionMode: string;
	    allowedTools?: string[];
	    explicitUnrestricted?: boolean;
	    allowedEffects?: string[];
	    targetFiles?: string[];
	    verifyCmd?: string;
	    scopeDigest?: string;
	    workspace?: string;
	    workspaceGeneration?: number;
	    revoked?: boolean;
	    revokedReason?: string;
	
	    static createFrom(source: any = {}) {
	        return new TaskPermissionScope(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.permissionMode = source["permissionMode"];
	        this.allowedTools = source["allowedTools"];
	        this.explicitUnrestricted = source["explicitUnrestricted"];
	        this.allowedEffects = source["allowedEffects"];
	        this.targetFiles = source["targetFiles"];
	        this.verifyCmd = source["verifyCmd"];
	        this.scopeDigest = source["scopeDigest"];
	        this.workspace = source["workspace"];
	        this.workspaceGeneration = source["workspaceGeneration"];
	        this.revoked = source["revoked"];
	        this.revokedReason = source["revokedReason"];
	    }
	}
	export class TaskContextSnapshot {
	    summary: string;
	    systemPrompt?: string;
	    conversationMessages?: any[];
	    activeMemoryIds?: string[];
	    activeSkillIds?: string[];
	    artifactRefs?: string[];
	    lastCompletedStepId?: string;
	    lastTurn?: number;
	    maxTurns?: number;
	    capturedAt?: time.Time;
	
	    static createFrom(source: any = {}) {
	        return new TaskContextSnapshot(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.summary = source["summary"];
	        this.systemPrompt = source["systemPrompt"];
	        this.conversationMessages = source["conversationMessages"];
	        this.activeMemoryIds = source["activeMemoryIds"];
	        this.activeSkillIds = source["activeSkillIds"];
	        this.artifactRefs = source["artifactRefs"];
	        this.lastCompletedStepId = source["lastCompletedStepId"];
	        this.lastTurn = source["lastTurn"];
	        this.maxTurns = source["maxTurns"];
	        this.capturedAt = this.convertValues(source["capturedAt"], time.Time);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class WALReference {
	    operationId: string;
	    tool: string;
	    stage: string;
	    outcome: string;
	    idempotent: boolean;
	    hasExternalEffect: boolean;
	    httpModelPending?: boolean;
	    subprocessExited?: boolean;
	    receiptPersisted?: boolean;
	    sourceFingerprint?: string;
	    preimageDigest?: string;
	    postimageDigest?: string;
	    authorityGrantId?: string;
	    checkpointGen?: number;
	    recordedAt: time.Time;
	
	    static createFrom(source: any = {}) {
	        return new WALReference(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.operationId = source["operationId"];
	        this.tool = source["tool"];
	        this.stage = source["stage"];
	        this.outcome = source["outcome"];
	        this.idempotent = source["idempotent"];
	        this.hasExternalEffect = source["hasExternalEffect"];
	        this.httpModelPending = source["httpModelPending"];
	        this.subprocessExited = source["subprocessExited"];
	        this.receiptPersisted = source["receiptPersisted"];
	        this.sourceFingerprint = source["sourceFingerprint"];
	        this.preimageDigest = source["preimageDigest"];
	        this.postimageDigest = source["postimageDigest"];
	        this.authorityGrantId = source["authorityGrantId"];
	        this.checkpointGen = source["checkpointGen"];
	        this.recordedAt = this.convertValues(source["recordedAt"], time.Time);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class TaskStep {
	    id: string;
	    operationId: string;
	    tool: string;
	    arguments?: Record<string, any>;
	    summary: string;
	    idempotent: boolean;
	    hasExternalEffect: boolean;
	    status: string;
	    resultRef?: string;
	    targetPath?: string;
	    preimageSha256?: string;
	    postimageSha256?: string;
	    workspaceGeneration?: number;
	    receiptDigest?: string;
	
	    static createFrom(source: any = {}) {
	        return new TaskStep(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.operationId = source["operationId"];
	        this.tool = source["tool"];
	        this.arguments = source["arguments"];
	        this.summary = source["summary"];
	        this.idempotent = source["idempotent"];
	        this.hasExternalEffect = source["hasExternalEffect"];
	        this.status = source["status"];
	        this.resultRef = source["resultRef"];
	        this.targetPath = source["targetPath"];
	        this.preimageSha256 = source["preimageSha256"];
	        this.postimageSha256 = source["postimageSha256"];
	        this.workspaceGeneration = source["workspaceGeneration"];
	        this.receiptDigest = source["receiptDigest"];
	    }
	}
	export class ResumableTask {
	    taskId: string;
	    sessionId: string;
	    workspace: string;
	    workspaceGeneration?: number;
	    sourceBaselineFingerprint: string;
	    modelId?: string;
	    providerId?: string;
	    objective: string;
	    completedSteps: TaskStep[];
	    pendingSteps: TaskStep[];
	    operationIds: string[];
	    walRefs: WALReference[];
	    checkpointId?: string;
	    receipts: ExecutionReceipt[];
	    approval: ApprovalBinding;
	    contextSnapshot?: TaskContextSnapshot;
	    permissionScope?: TaskPermissionScope;
	    budget?: TaskBudgetState;
	    executionJournal?: TaskJournalEntry[];
	    toolResultRefs: string[];
	    recoveryEligibility: string;
	    status: string;
	    fencingToken: number;
	    leaseOwnerPid?: number;
	    leaseInstanceId?: string;
	    leaseAcquiredAt?: time.Time;
	    lastError?: string;
	    checksum: string;
	    createdAt: time.Time;
	    updatedAt: time.Time;
	
	    static createFrom(source: any = {}) {
	        return new ResumableTask(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.taskId = source["taskId"];
	        this.sessionId = source["sessionId"];
	        this.workspace = source["workspace"];
	        this.workspaceGeneration = source["workspaceGeneration"];
	        this.sourceBaselineFingerprint = source["sourceBaselineFingerprint"];
	        this.modelId = source["modelId"];
	        this.providerId = source["providerId"];
	        this.objective = source["objective"];
	        this.completedSteps = this.convertValues(source["completedSteps"], TaskStep);
	        this.pendingSteps = this.convertValues(source["pendingSteps"], TaskStep);
	        this.operationIds = source["operationIds"];
	        this.walRefs = this.convertValues(source["walRefs"], WALReference);
	        this.checkpointId = source["checkpointId"];
	        this.receipts = this.convertValues(source["receipts"], ExecutionReceipt);
	        this.approval = this.convertValues(source["approval"], ApprovalBinding);
	        this.contextSnapshot = this.convertValues(source["contextSnapshot"], TaskContextSnapshot);
	        this.permissionScope = this.convertValues(source["permissionScope"], TaskPermissionScope);
	        this.budget = this.convertValues(source["budget"], TaskBudgetState);
	        this.executionJournal = this.convertValues(source["executionJournal"], TaskJournalEntry);
	        this.toolResultRefs = source["toolResultRefs"];
	        this.recoveryEligibility = source["recoveryEligibility"];
	        this.status = source["status"];
	        this.fencingToken = source["fencingToken"];
	        this.leaseOwnerPid = source["leaseOwnerPid"];
	        this.leaseInstanceId = source["leaseInstanceId"];
	        this.leaseAcquiredAt = this.convertValues(source["leaseAcquiredAt"], time.Time);
	        this.lastError = source["lastError"];
	        this.checksum = source["checksum"];
	        this.createdAt = this.convertValues(source["createdAt"], time.Time);
	        this.updatedAt = this.convertValues(source["updatedAt"], time.Time);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ResumePlan {
	    taskId: string;
	    currentStatus: string;
	    eligibility: string;
	    canResumeAutomatically: boolean;
	    requiresHumanApproval: boolean;
	    requiresReconciliation: boolean;
	    sourceMatches: boolean;
	    authorityValid: boolean;
	    permissionsValid: boolean;
	    budgetValid: boolean;
	    restoredContext?: TaskContextSnapshot;
	    permissionSnapshot?: TaskPermissionScope;
	    budgetSnapshot?: TaskBudgetState;
	    alreadyCommittedSteps: TaskStep[];
	    safePendingSteps: TaskStep[];
	    nonIdempotentPendingSteps: TaskStep[];
	    unknownEffectSteps: TaskStep[];
	    warnings: string[];
	    checkpointId?: string;
	    fencingToken: number;
	    reconcileDurationMs: number;
	
	    static createFrom(source: any = {}) {
	        return new ResumePlan(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.taskId = source["taskId"];
	        this.currentStatus = source["currentStatus"];
	        this.eligibility = source["eligibility"];
	        this.canResumeAutomatically = source["canResumeAutomatically"];
	        this.requiresHumanApproval = source["requiresHumanApproval"];
	        this.requiresReconciliation = source["requiresReconciliation"];
	        this.sourceMatches = source["sourceMatches"];
	        this.authorityValid = source["authorityValid"];
	        this.permissionsValid = source["permissionsValid"];
	        this.budgetValid = source["budgetValid"];
	        this.restoredContext = this.convertValues(source["restoredContext"], TaskContextSnapshot);
	        this.permissionSnapshot = this.convertValues(source["permissionSnapshot"], TaskPermissionScope);
	        this.budgetSnapshot = this.convertValues(source["budgetSnapshot"], TaskBudgetState);
	        this.alreadyCommittedSteps = this.convertValues(source["alreadyCommittedSteps"], TaskStep);
	        this.safePendingSteps = this.convertValues(source["safePendingSteps"], TaskStep);
	        this.nonIdempotentPendingSteps = this.convertValues(source["nonIdempotentPendingSteps"], TaskStep);
	        this.unknownEffectSteps = this.convertValues(source["unknownEffectSteps"], TaskStep);
	        this.warnings = source["warnings"];
	        this.checkpointId = source["checkpointId"];
	        this.fencingToken = source["fencingToken"];
	        this.reconcileDurationMs = source["reconcileDurationMs"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	
	
	
	
	

}

export namespace capabilities {
	
	export class MetricTradeoffEvidence {
	    subject: string;
	    baseline_label?: string;
	    latency_baseline_ns?: number;
	    latency_candidate_ns?: number;
	    observed_speedup_x?: number;
	    bytes_per_op_baseline?: number;
	    bytes_per_op_candidate?: number;
	    allocs_per_op_baseline?: number;
	    allocs_per_op_candidate?: number;
	    baseline_cv?: number;
	    candidate_cv?: number;
	    statistically_verified: boolean;
	
	    static createFrom(source: any = {}) {
	        return new MetricTradeoffEvidence(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.subject = source["subject"];
	        this.baseline_label = source["baseline_label"];
	        this.latency_baseline_ns = source["latency_baseline_ns"];
	        this.latency_candidate_ns = source["latency_candidate_ns"];
	        this.observed_speedup_x = source["observed_speedup_x"];
	        this.bytes_per_op_baseline = source["bytes_per_op_baseline"];
	        this.bytes_per_op_candidate = source["bytes_per_op_candidate"];
	        this.allocs_per_op_baseline = source["allocs_per_op_baseline"];
	        this.allocs_per_op_candidate = source["allocs_per_op_candidate"];
	        this.baseline_cv = source["baseline_cv"];
	        this.candidate_cv = source["candidate_cv"];
	        this.statistically_verified = source["statistically_verified"];
	    }
	}
	export class AuthoritativeVerdictEvidence {
	    subject_id?: string;
	    evidence_id?: string;
	    source_kind?: string;
	    host_verdict_kind: string;
	    host_verdict_label: string;
	    proposed_status_label?: string;
	    status_diverges?: boolean;
	    reason?: string;
	    tradeoffs?: MetricTradeoffEvidence[];
	
	    static createFrom(source: any = {}) {
	        return new AuthoritativeVerdictEvidence(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.subject_id = source["subject_id"];
	        this.evidence_id = source["evidence_id"];
	        this.source_kind = source["source_kind"];
	        this.host_verdict_kind = source["host_verdict_kind"];
	        this.host_verdict_label = source["host_verdict_label"];
	        this.proposed_status_label = source["proposed_status_label"];
	        this.status_diverges = source["status_diverges"];
	        this.reason = source["reason"];
	        this.tradeoffs = this.convertValues(source["tradeoffs"], MetricTradeoffEvidence);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class OracleMetric {
	    name: string;
	    unit: string;
	    goal: string;
	
	    static createFrom(source: any = {}) {
	        return new OracleMetric(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.unit = source["unit"];
	        this.goal = source["goal"];
	    }
	}
	export class OracleBudgets {
	    timeout_seconds: number;
	    max_output_bytes: number;
	    max_trials: number;
	    max_parallel: number;
	
	    static createFrom(source: any = {}) {
	        return new OracleBudgets(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.timeout_seconds = source["timeout_seconds"];
	        this.max_output_bytes = source["max_output_bytes"];
	        this.max_trials = source["max_trials"];
	        this.max_parallel = source["max_parallel"];
	    }
	}
	export class CommonOracleConfig {
	    id: string;
	    version: number;
	    baseline_identity: string;
	    baseline_source_fingerprint: string;
	    argv: string[];
	    working_directory_policy: string;
	    harness_hashes: Record<string, string>;
	    artifact_hashes: Record<string, string>;
	    required_tests: string[];
	    toolchain_version: string;
	    toolchain_hash: string;
	    environment_allowlist: Record<string, string>;
	    budgets: OracleBudgets;
	    expected_outcomes: string[];
	    metrics: OracleMetric[];
	    repetitions: number;
	    max_coefficient_variation: number;
	    improvement_threshold: number;
	    equivalence_tolerance: number;
	
	    static createFrom(source: any = {}) {
	        return new CommonOracleConfig(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.version = source["version"];
	        this.baseline_identity = source["baseline_identity"];
	        this.baseline_source_fingerprint = source["baseline_source_fingerprint"];
	        this.argv = source["argv"];
	        this.working_directory_policy = source["working_directory_policy"];
	        this.harness_hashes = source["harness_hashes"];
	        this.artifact_hashes = source["artifact_hashes"];
	        this.required_tests = source["required_tests"];
	        this.toolchain_version = source["toolchain_version"];
	        this.toolchain_hash = source["toolchain_hash"];
	        this.environment_allowlist = source["environment_allowlist"];
	        this.budgets = this.convertValues(source["budgets"], OracleBudgets);
	        this.expected_outcomes = source["expected_outcomes"];
	        this.metrics = this.convertValues(source["metrics"], OracleMetric);
	        this.repetitions = source["repetitions"];
	        this.max_coefficient_variation = source["max_coefficient_variation"];
	        this.improvement_threshold = source["improvement_threshold"];
	        this.equivalence_tolerance = source["equivalence_tolerance"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class OperationExecutionMeta {
	    taskId?: string;
	    origin?: string;
	    epoch?: number;
	    revision?: number;
	    requestId: string;
	    operationId: string;
	    attemptId: string;
	
	    static createFrom(source: any = {}) {
	        return new OperationExecutionMeta(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.taskId = source["taskId"];
	        this.origin = source["origin"];
	        this.epoch = source["epoch"];
	        this.revision = source["revision"];
	        this.requestId = source["requestId"];
	        this.operationId = source["operationId"];
	        this.attemptId = source["attemptId"];
	    }
	}
	export class EvidenceRecord {
	    kind: string;
	    verifier_id: string;
	    identity: OperationExecutionMeta;
	    source_fingerprint?: string;
	    exit_code?: number;
	    work_dir?: string;
	    artifact_hashes?: Record<string, string>;
	
	    static createFrom(source: any = {}) {
	        return new EvidenceRecord(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.kind = source["kind"];
	        this.verifier_id = source["verifier_id"];
	        this.identity = this.convertValues(source["identity"], OperationExecutionMeta);
	        this.source_fingerprint = source["source_fingerprint"];
	        this.exit_code = source["exit_code"];
	        this.work_dir = source["work_dir"];
	        this.artifact_hashes = source["artifact_hashes"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ExecutionBoundaryEvidence {
	    enforced: boolean;
	    kind?: string;
	    pre_launch_blocked?: boolean;
	    direct_argv?: boolean;
	    low_integrity_token?: boolean;
	    job_object_isolated?: boolean;
	    sanitized_env?: boolean;
	    hermetic_offline_toolchain?: boolean;
	    pure_go_import_closure?: boolean;
	    external_effects_blocked: boolean;
	
	    static createFrom(source: any = {}) {
	        return new ExecutionBoundaryEvidence(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enforced = source["enforced"];
	        this.kind = source["kind"];
	        this.pre_launch_blocked = source["pre_launch_blocked"];
	        this.direct_argv = source["direct_argv"];
	        this.low_integrity_token = source["low_integrity_token"];
	        this.job_object_isolated = source["job_object_isolated"];
	        this.sanitized_env = source["sanitized_env"];
	        this.hermetic_offline_toolchain = source["hermetic_offline_toolchain"];
	        this.pure_go_import_closure = source["pure_go_import_closure"];
	        this.external_effects_blocked = source["external_effects_blocked"];
	    }
	}
	
	
	
	
	export class TaskEvent {
	    revision?: number;
	    epoch?: string;
	    id: string;
	    task_id: string;
	    attempt_id?: string;
	    kind: string;
	    status: string;
	    fingerprint: string;
	    producer: string;
	
	    static createFrom(source: any = {}) {
	        return new TaskEvent(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.revision = source["revision"];
	        this.epoch = source["epoch"];
	        this.id = source["id"];
	        this.task_id = source["task_id"];
	        this.attempt_id = source["attempt_id"];
	        this.kind = source["kind"];
	        this.status = source["status"];
	        this.fingerprint = source["fingerprint"];
	        this.producer = source["producer"];
	    }
	}
	export class TaskReceipt {
	    evidence?: EvidenceRecord[];
	    id: string;
	    tool?: string;
	    outcome: string;
	    verified: boolean;
	
	    static createFrom(source: any = {}) {
	        return new TaskReceipt(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.evidence = this.convertValues(source["evidence"], EvidenceRecord);
	        this.id = source["id"];
	        this.tool = source["tool"];
	        this.outcome = source["outcome"];
	        this.verified = source["verified"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class TaskIdentity {
	    source: string;
	    namespace: string;
	    session_id?: string;
	    native_id: string;
	
	    static createFrom(source: any = {}) {
	        return new TaskIdentity(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.source = source["source"];
	        this.namespace = source["namespace"];
	        this.session_id = source["session_id"];
	        this.native_id = source["native_id"];
	    }
	}
	export class TaskResourceBudget {
	    private_bytes?: number;
	    worker_slots?: number;
	
	    static createFrom(source: any = {}) {
	        return new TaskResourceBudget(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.private_bytes = source["private_bytes"];
	        this.worker_slots = source["worker_slots"];
	    }
	}
	export class TaskContractV1 {
	    version: string;
	    task_id: string;
	    parent_task_id?: string;
	    parent_session_id?: string;
	    origin: string;
	    owner?: string;
	    worker_id?: string;
	    executor_model_id?: string;
	    workspace_id?: string;
	    session_id?: string;
	    correlation_id?: string;
	    operation_id?: string;
	    requested_capabilities?: string[];
	    permissions?: string[];
	    status: string;
	    legacy_status: string;
	    verification: string;
	    failure_class?: string;
	    result?: string;
	    artifacts?: string[];
	    progress?: number;
	    created_at?: time.Time;
	    updated_at?: time.Time;
	    deadline?: time.Time;
	    resource_budget?: TaskResourceBudget;
	    token_budget?: number;
	    attempt_count?: number;
	    lease_epoch?: number;
	    checkpoint_id?: string;
	    canonical_task_id?: string;
	    identity?: TaskIdentity;
	    attempt_id?: string;
	    receipts?: TaskReceipt[];
	    event?: TaskEvent;
	    result_ref?: string;
	    provenance?: string;
	    observation_revision?: number;
	
	    static createFrom(source: any = {}) {
	        return new TaskContractV1(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.version = source["version"];
	        this.task_id = source["task_id"];
	        this.parent_task_id = source["parent_task_id"];
	        this.parent_session_id = source["parent_session_id"];
	        this.origin = source["origin"];
	        this.owner = source["owner"];
	        this.worker_id = source["worker_id"];
	        this.executor_model_id = source["executor_model_id"];
	        this.workspace_id = source["workspace_id"];
	        this.session_id = source["session_id"];
	        this.correlation_id = source["correlation_id"];
	        this.operation_id = source["operation_id"];
	        this.requested_capabilities = source["requested_capabilities"];
	        this.permissions = source["permissions"];
	        this.status = source["status"];
	        this.legacy_status = source["legacy_status"];
	        this.verification = source["verification"];
	        this.failure_class = source["failure_class"];
	        this.result = source["result"];
	        this.artifacts = source["artifacts"];
	        this.progress = source["progress"];
	        this.created_at = this.convertValues(source["created_at"], time.Time);
	        this.updated_at = this.convertValues(source["updated_at"], time.Time);
	        this.deadline = this.convertValues(source["deadline"], time.Time);
	        this.resource_budget = this.convertValues(source["resource_budget"], TaskResourceBudget);
	        this.token_budget = source["token_budget"];
	        this.attempt_count = source["attempt_count"];
	        this.lease_epoch = source["lease_epoch"];
	        this.checkpoint_id = source["checkpoint_id"];
	        this.canonical_task_id = source["canonical_task_id"];
	        this.identity = this.convertValues(source["identity"], TaskIdentity);
	        this.attempt_id = source["attempt_id"];
	        this.receipts = this.convertValues(source["receipts"], TaskReceipt);
	        this.event = this.convertValues(source["event"], TaskEvent);
	        this.result_ref = source["result_ref"];
	        this.provenance = source["provenance"];
	        this.observation_revision = source["observation_revision"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	
	
	export class ToolDefinition {
	    name: string;
	    description: string;
	    category: string;
	    parameters: Record<string, any>;
	    requiresAuth: boolean;
	    deferred?: boolean;
	    effects?: string[];
	
	    static createFrom(source: any = {}) {
	        return new ToolDefinition(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.description = source["description"];
	        this.category = source["category"];
	        this.parameters = source["parameters"];
	        this.requiresAuth = source["requiresAuth"];
	        this.deferred = source["deferred"];
	        this.effects = source["effects"];
	    }
	}

}

export namespace causal {
	
	export class ChangeRecord {
	    file: string;
	    symbol?: string;
	    diffSummary: string;
	    beforeHash?: string;
	    afterHash?: string;
	
	    static createFrom(source: any = {}) {
	        return new ChangeRecord(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.file = source["file"];
	        this.symbol = source["symbol"];
	        this.diffSummary = source["diffSummary"];
	        this.beforeHash = source["beforeHash"];
	        this.afterHash = source["afterHash"];
	    }
	}
	export class FailureObservation {
	    testName: string;
	    errorMessage: string;
	    stackTrace: string;
	    failedFile: string;
	    failedLine: number;
	    operationId: string;
	    receiptId: string;
	    exitCode?: number;
	
	    static createFrom(source: any = {}) {
	        return new FailureObservation(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.testName = source["testName"];
	        this.errorMessage = source["errorMessage"];
	        this.stackTrace = source["stackTrace"];
	        this.failedFile = source["failedFile"];
	        this.failedLine = source["failedLine"];
	        this.operationId = source["operationId"];
	        this.receiptId = source["receiptId"];
	        this.exitCode = source["exitCode"];
	    }
	}
	export class AnalysisRequest {
	    id: string;
	    observation: FailureObservation;
	    changes?: ChangeRecord[];
	    dirtyDrafts?: impact.DirtyDraft[];
	    oracleCommand?: string;
	
	    static createFrom(source: any = {}) {
	        return new AnalysisRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.observation = this.convertValues(source["observation"], FailureObservation);
	        this.changes = this.convertValues(source["changes"], ChangeRecord);
	        this.dirtyDrafts = this.convertValues(source["dirtyDrafts"], impact.DirtyDraft);
	        this.oracleCommand = source["oracleCommand"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class CandidateCause {
	    id: string;
	    symbolId: string;
	    symbolName: string;
	    file: string;
	    line: number;
	    sourceFingerprint: string;
	    status: string;
	    heuristic: boolean;
	    confidenceLabel: string;
	    rationale: string;
	    evidenceIds: string[];
	    experimentId?: string;
	    interventionArm?: string;
	    oracleDigest?: string;
	    oracleVerdict?: string;
	    boundTrialIds?: string[];
	    boundArtifactHashes?: string[];
	    negativeControlFailed?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new CandidateCause(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.symbolId = source["symbolId"];
	        this.symbolName = source["symbolName"];
	        this.file = source["file"];
	        this.line = source["line"];
	        this.sourceFingerprint = source["sourceFingerprint"];
	        this.status = source["status"];
	        this.heuristic = source["heuristic"];
	        this.confidenceLabel = source["confidenceLabel"];
	        this.rationale = source["rationale"];
	        this.evidenceIds = source["evidenceIds"];
	        this.experimentId = source["experimentId"];
	        this.interventionArm = source["interventionArm"];
	        this.oracleDigest = source["oracleDigest"];
	        this.oracleVerdict = source["oracleVerdict"];
	        this.boundTrialIds = source["boundTrialIds"];
	        this.boundArtifactHashes = source["boundArtifactHashes"];
	        this.negativeControlFailed = source["negativeControlFailed"];
	    }
	}
	
	export class ExperimentProposal {
	    id: string;
	    investigationId: string;
	    hypothesisId: string;
	    sourceBaseline: string;
	    diskSnapshotId: string;
	    pinnedOracle: string;
	    allowedTargets: string[];
	    expectedObservation: string;
	    executionPolicy: string;
	    status: string;
	    createdAt: time.Time;
	
	    static createFrom(source: any = {}) {
	        return new ExperimentProposal(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.investigationId = source["investigationId"];
	        this.hypothesisId = source["hypothesisId"];
	        this.sourceBaseline = source["sourceBaseline"];
	        this.diskSnapshotId = source["diskSnapshotId"];
	        this.pinnedOracle = source["pinnedOracle"];
	        this.allowedTargets = source["allowedTargets"];
	        this.expectedObservation = source["expectedObservation"];
	        this.executionPolicy = source["executionPolicy"];
	        this.status = source["status"];
	        this.createdAt = this.convertValues(source["createdAt"], time.Time);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class TimelineEntry {
	    id: string;
	    timestamp: time.Time;
	    kind: string;
	    summary: string;
	    detail?: string;
	    sourceFingerprint: string;
	    operationId?: string;
	    trialId?: string;
	    status: string;
	    untrusted: boolean;
	    injectionFlagged?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new TimelineEntry(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.timestamp = this.convertValues(source["timestamp"], time.Time);
	        this.kind = source["kind"];
	        this.summary = source["summary"];
	        this.detail = source["detail"];
	        this.sourceFingerprint = source["sourceFingerprint"];
	        this.operationId = source["operationId"];
	        this.trialId = source["trialId"];
	        this.status = source["status"];
	        this.untrusted = source["untrusted"];
	        this.injectionFlagged = source["injectionFlagged"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Investigation {
	    id: string;
	    workspace: string;
	    sourceSnapshotId: string;
	    diskSnapshotId: string;
	    snapshotMode: string;
	    status: string;
	    findingSummary: string;
	    observation: FailureObservation;
	    changes: ChangeRecord[];
	    candidates: CandidateCause[];
	    timeline: TimelineEntry[];
	    proposals: ExperimentProposal[];
	    untrustedSanitized: boolean;
	    warnings: string[];
	    checksum: string;
	    createdAt: time.Time;
	    updatedAt: time.Time;
	
	    static createFrom(source: any = {}) {
	        return new Investigation(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.workspace = source["workspace"];
	        this.sourceSnapshotId = source["sourceSnapshotId"];
	        this.diskSnapshotId = source["diskSnapshotId"];
	        this.snapshotMode = source["snapshotMode"];
	        this.status = source["status"];
	        this.findingSummary = source["findingSummary"];
	        this.observation = this.convertValues(source["observation"], FailureObservation);
	        this.changes = this.convertValues(source["changes"], ChangeRecord);
	        this.candidates = this.convertValues(source["candidates"], CandidateCause);
	        this.timeline = this.convertValues(source["timeline"], TimelineEntry);
	        this.proposals = this.convertValues(source["proposals"], ExperimentProposal);
	        this.untrustedSanitized = source["untrustedSanitized"];
	        this.warnings = source["warnings"];
	        this.checksum = source["checksum"];
	        this.createdAt = this.convertValues(source["createdAt"], time.Time);
	        this.updatedAt = this.convertValues(source["updatedAt"], time.Time);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace context {
	
	export class LearningRecord {
	    id: string;
	    workspace: string;
	    taskId: string;
	    sourceKind: string;
	    observation: string;
	    evidenceRefs: string[];
	    sourceFingerprint: string;
	    oracleDigest?: string;
	    applicabilityScope: string;
	    failureLimitations?: string;
	    confidenceCategory: string;
	    status: string;
	    reviewAuthority: string;
	    isModelGenerated: boolean;
	    negativeResult: boolean;
	    inconclusiveResult?: boolean;
	    contradictsIds?: string[];
	    untrustedSanitized: boolean;
	    createdAt: time.Time;
	    reviewedAt?: time.Time;
	    updatedAt: time.Time;
	    checksum: string;
	
	    static createFrom(source: any = {}) {
	        return new LearningRecord(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.workspace = source["workspace"];
	        this.taskId = source["taskId"];
	        this.sourceKind = source["sourceKind"];
	        this.observation = source["observation"];
	        this.evidenceRefs = source["evidenceRefs"];
	        this.sourceFingerprint = source["sourceFingerprint"];
	        this.oracleDigest = source["oracleDigest"];
	        this.applicabilityScope = source["applicabilityScope"];
	        this.failureLimitations = source["failureLimitations"];
	        this.confidenceCategory = source["confidenceCategory"];
	        this.status = source["status"];
	        this.reviewAuthority = source["reviewAuthority"];
	        this.isModelGenerated = source["isModelGenerated"];
	        this.negativeResult = source["negativeResult"];
	        this.inconclusiveResult = source["inconclusiveResult"];
	        this.contradictsIds = source["contradictsIds"];
	        this.untrustedSanitized = source["untrustedSanitized"];
	        this.createdAt = this.convertValues(source["createdAt"], time.Time);
	        this.reviewedAt = this.convertValues(source["reviewedAt"], time.Time);
	        this.updatedAt = this.convertValues(source["updatedAt"], time.Time);
	        this.checksum = source["checksum"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class MemoryCandidate {
	    id: string;
	    namespace: string;
	    kind: string;
	    content: string;
	    source: string;
	    sourceHash: string;
	    createdAt: string;
	    status: string;
	
	    static createFrom(source: any = {}) {
	        return new MemoryCandidate(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.namespace = source["namespace"];
	        this.kind = source["kind"];
	        this.content = source["content"];
	        this.source = source["source"];
	        this.sourceHash = source["sourceHash"];
	        this.createdAt = source["createdAt"];
	        this.status = source["status"];
	    }
	}
	export class RetrievedLearning {
	    record: LearningRecord;
	    label: string;
	    estimatedTokens: number;
	    hasContradiction: boolean;
	
	    static createFrom(source: any = {}) {
	        return new RetrievedLearning(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.record = this.convertValues(source["record"], LearningRecord);
	        this.label = source["label"];
	        this.estimatedTokens = source["estimatedTokens"];
	        this.hasContradiction = source["hasContradiction"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class RetrievalResult {
	    query: string;
	    workspace: string;
	    sourceFingerprint: string;
	    items: RetrievedLearning[];
	    skippedStale: number;
	    skippedRevoked: number;
	    skippedTampered: number;
	    skippedBudget: number;
	    estimatedTokensUsed: number;
	    tokenBudget: number;
	    durationMs: number;
	
	    static createFrom(source: any = {}) {
	        return new RetrievalResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.query = source["query"];
	        this.workspace = source["workspace"];
	        this.sourceFingerprint = source["sourceFingerprint"];
	        this.items = this.convertValues(source["items"], RetrievedLearning);
	        this.skippedStale = source["skippedStale"];
	        this.skippedRevoked = source["skippedRevoked"];
	        this.skippedTampered = source["skippedTampered"];
	        this.skippedBudget = source["skippedBudget"];
	        this.estimatedTokensUsed = source["estimatedTokensUsed"];
	        this.tokenBudget = source["tokenBudget"];
	        this.durationMs = source["durationMs"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace credentials {
	
	export class PooledCredential {
	    id: string;
	    label: string;
	    authType?: string;
	    priority: number;
	    source?: string;
	    accessToken?: string;
	    refreshToken?: string;
	    baseUrl?: string;
	    expiresAt?: string;
	    quotaGroup?: string;
	    quotaScopeMode?: string;
	    lastStatus?: string;
	    lastStatusAt?: number;
	    lastErrorCode?: number;
	    lastErrorReason?: string;
	    lastErrorMessage?: string;
	    lastErrorResetAt?: number;
	    statusClearedAt?: number;
	    failureReason?: string;
	    requestCount?: number;
	    modelCooldowns?: Record<string, number>;
	
	    static createFrom(source: any = {}) {
	        return new PooledCredential(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.label = source["label"];
	        this.authType = source["authType"];
	        this.priority = source["priority"];
	        this.source = source["source"];
	        this.accessToken = source["accessToken"];
	        this.refreshToken = source["refreshToken"];
	        this.baseUrl = source["baseUrl"];
	        this.expiresAt = source["expiresAt"];
	        this.quotaGroup = source["quotaGroup"];
	        this.quotaScopeMode = source["quotaScopeMode"];
	        this.lastStatus = source["lastStatus"];
	        this.lastStatusAt = source["lastStatusAt"];
	        this.lastErrorCode = source["lastErrorCode"];
	        this.lastErrorReason = source["lastErrorReason"];
	        this.lastErrorMessage = source["lastErrorMessage"];
	        this.lastErrorResetAt = source["lastErrorResetAt"];
	        this.statusClearedAt = source["statusClearedAt"];
	        this.failureReason = source["failureReason"];
	        this.requestCount = source["requestCount"];
	        this.modelCooldowns = source["modelCooldowns"];
	    }
	}

}

export namespace desktop {
	
	export class ControlHealth {
	    installed: boolean;
	    ready: boolean;
	    version: string;
	    platform: string;
	    accessibility: string;
	    error?: string;
	
	    static createFrom(source: any = {}) {
	        return new ControlHealth(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.installed = source["installed"];
	        this.ready = source["ready"];
	        this.version = source["version"];
	        this.platform = source["platform"];
	        this.accessibility = source["accessibility"];
	        this.error = source["error"];
	    }
	}

}

export namespace effort {
	
	export class ReasoningSettings {
	    global?: string;
	    overrides?: Record<string, string>;
	
	    static createFrom(source: any = {}) {
	        return new ReasoningSettings(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.global = source["global"];
	        this.overrides = source["overrides"];
	    }
	}

}

export namespace ertb {
	
	export class V4PatchDirective {
	    targetFile: string;
	    startLine: number;
	    endLine: number;
	    anchorHash?: string;
	    newString: string;
	    encoding?: string;
	
	    static createFrom(source: any = {}) {
	        return new V4PatchDirective(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.targetFile = source["targetFile"];
	        this.startLine = source["startLine"];
	        this.endLine = source["endLine"];
	        this.anchorHash = source["anchorHash"];
	        this.newString = source["newString"];
	        this.encoding = source["encoding"];
	    }
	}

}

export namespace experiments {
	
	export class ArmDecision {
	    arm: string;
	    comparison: string;
	    reason: string;
	    samples?: number[];
	    median?: number;
	    coefficient_variation?: number;
	
	    static createFrom(source: any = {}) {
	        return new ArmDecision(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.arm = source["arm"];
	        this.comparison = source["comparison"];
	        this.reason = source["reason"];
	        this.samples = source["samples"];
	        this.median = source["median"];
	        this.coefficient_variation = source["coefficient_variation"];
	    }
	}
	export class BenchmarkSample {
	    name: string;
	    iterations: number;
	    ns_per_op: number;
	    bytes_per_op?: number;
	    allocs_per_op?: number;
	
	    static createFrom(source: any = {}) {
	        return new BenchmarkSample(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.iterations = source["iterations"];
	        this.ns_per_op = source["ns_per_op"];
	        this.bytes_per_op = source["bytes_per_op"];
	        this.allocs_per_op = source["allocs_per_op"];
	    }
	}
	export class BoundaryDecision {
	    profile: string;
	    status: string;
	    containment: string;
	    filesystem: string;
	    network: string;
	    desktop: string;
	    resources: string;
	    reason: string;
	
	    static createFrom(source: any = {}) {
	        return new BoundaryDecision(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.profile = source["profile"];
	        this.status = source["status"];
	        this.containment = source["containment"];
	        this.filesystem = source["filesystem"];
	        this.network = source["network"];
	        this.desktop = source["desktop"];
	        this.resources = source["resources"];
	        this.reason = source["reason"];
	    }
	}
	export class CorpusTask {
	    id: string;
	    domain: string;
	    objective: string;
	    targets: string[];
	    acceptance: string;
	
	    static createFrom(source: any = {}) {
	        return new CorpusTask(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.domain = source["domain"];
	        this.objective = source["objective"];
	        this.targets = source["targets"];
	        this.acceptance = source["acceptance"];
	    }
	}
	export class Decision {
	    winner?: string;
	    outcome: string;
	    rationale: string;
	    statistical_limitations?: string;
	    arms: ArmDecision[];
	
	    static createFrom(source: any = {}) {
	        return new Decision(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.winner = source["winner"];
	        this.outcome = source["outcome"];
	        this.rationale = source["rationale"];
	        this.statistical_limitations = source["statistical_limitations"];
	        this.arms = this.convertValues(source["arms"], ArmDecision);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ProcessReceipt {
	    task_id: string;
	    argv: string[];
	    directory: string;
	    environment_digest: string;
	    done: boolean;
	    canceled: boolean;
	    exit_code?: number;
	    output_bytes: number;
	    truncated: boolean;
	    error?: string;
	    boundary?: capabilities.ExecutionBoundaryEvidence;
	
	    static createFrom(source: any = {}) {
	        return new ProcessReceipt(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.task_id = source["task_id"];
	        this.argv = source["argv"];
	        this.directory = source["directory"];
	        this.environment_digest = source["environment_digest"];
	        this.done = source["done"];
	        this.canceled = source["canceled"];
	        this.exit_code = source["exit_code"];
	        this.output_bytes = source["output_bytes"];
	        this.truncated = source["truncated"];
	        this.error = source["error"];
	        this.boundary = this.convertValues(source["boundary"], capabilities.ExecutionBoundaryEvidence);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Trial {
	    id: string;
	    arm: string;
	    repetition: number;
	    status: string;
	    outcome: string;
	    source_fingerprint: string;
	    common_oracle: string;
	    receipt: ProcessReceipt;
	    tests: Record<string, string>;
	    benchmarks: BenchmarkSample[];
	    evidence: capabilities.EvidenceRecord[];
	    raw_log: string;
	    raw_sha256: string;
	    duration_ms: number;
	    reason: string;
	    started_at: string;
	
	    static createFrom(source: any = {}) {
	        return new Trial(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.arm = source["arm"];
	        this.repetition = source["repetition"];
	        this.status = source["status"];
	        this.outcome = source["outcome"];
	        this.source_fingerprint = source["source_fingerprint"];
	        this.common_oracle = source["common_oracle"];
	        this.receipt = this.convertValues(source["receipt"], ProcessReceipt);
	        this.tests = source["tests"];
	        this.benchmarks = this.convertValues(source["benchmarks"], BenchmarkSample);
	        this.evidence = this.convertValues(source["evidence"], capabilities.EvidenceRecord);
	        this.raw_log = source["raw_log"];
	        this.raw_sha256 = source["raw_sha256"];
	        this.duration_ms = source["duration_ms"];
	        this.reason = source["reason"];
	        this.started_at = source["started_at"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Variant {
	    lineage?: string;
	    revision?: number;
	    generation_status?: string;
	    id: string;
	    name: string;
	    root: string;
	    candidate_mode: string;
	    initial_source: Manifest;
	    source: Manifest;
	    diff: string;
	    prepared: boolean;
	    changed: boolean;
	    invalid_reason?: string;
	
	    static createFrom(source: any = {}) {
	        return new Variant(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.lineage = source["lineage"];
	        this.revision = source["revision"];
	        this.generation_status = source["generation_status"];
	        this.id = source["id"];
	        this.name = source["name"];
	        this.root = source["root"];
	        this.candidate_mode = source["candidate_mode"];
	        this.initial_source = this.convertValues(source["initial_source"], Manifest);
	        this.source = this.convertValues(source["source"], Manifest);
	        this.diff = source["diff"];
	        this.prepared = source["prepared"];
	        this.changed = source["changed"];
	        this.invalid_reason = source["invalid_reason"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class FileHash {
	    path: string;
	    sha256: string;
	
	    static createFrom(source: any = {}) {
	        return new FileHash(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.sha256 = source["sha256"];
	    }
	}
	export class Manifest {
	    files: FileHash[];
	    fingerprint: string;
	
	    static createFrom(source: any = {}) {
	        return new Manifest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.files = this.convertValues(source["files"], FileHash);
	        this.fingerprint = source["fingerprint"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SkillExecutionBinding {
	    skill_name: string;
	    skill_version: number;
	    content_sha256: string;
	    workspace_root: string;
	    workspace_generation: number;
	    task_id: string;
	    execution_boundary: string;
	    oracle_identity?: string;
	    skill_file_path: string;
	    execution_mode?: string;
	    runtime_model?: string;
	    runtime_session_id?: string;
	    runtime_receipt_refs?: string[];
	
	    static createFrom(source: any = {}) {
	        return new SkillExecutionBinding(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.skill_name = source["skill_name"];
	        this.skill_version = source["skill_version"];
	        this.content_sha256 = source["content_sha256"];
	        this.workspace_root = source["workspace_root"];
	        this.workspace_generation = source["workspace_generation"];
	        this.task_id = source["task_id"];
	        this.execution_boundary = source["execution_boundary"];
	        this.oracle_identity = source["oracle_identity"];
	        this.skill_file_path = source["skill_file_path"];
	        this.execution_mode = source["execution_mode"];
	        this.runtime_model = source["runtime_model"];
	        this.runtime_session_id = source["runtime_session_id"];
	        this.runtime_receipt_refs = source["runtime_receipt_refs"];
	    }
	}
	export class ResearchAttempt {
	    attempt_id?: string;
	    parent_attempt_id?: string;
	    baseline_fingerprint?: string;
	    model_request_ids?: string[];
	    receipt_digests?: string[];
	    diff_digest?: string;
	    candidate: string;
	    lineage: string;
	    revision: number;
	    status: string;
	    feedback: string;
	    model_summary: string;
	    error?: string;
	    protocol_errors: number;
	    tool_successes: number;
	    tool_rejections: number;
	    duration_ms: number;
	
	    static createFrom(source: any = {}) {
	        return new ResearchAttempt(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.attempt_id = source["attempt_id"];
	        this.parent_attempt_id = source["parent_attempt_id"];
	        this.baseline_fingerprint = source["baseline_fingerprint"];
	        this.model_request_ids = source["model_request_ids"];
	        this.receipt_digests = source["receipt_digests"];
	        this.diff_digest = source["diff_digest"];
	        this.candidate = source["candidate"];
	        this.lineage = source["lineage"];
	        this.revision = source["revision"];
	        this.status = source["status"];
	        this.feedback = source["feedback"];
	        this.model_summary = source["model_summary"];
	        this.error = source["error"];
	        this.protocol_errors = source["protocol_errors"];
	        this.tool_successes = source["tool_successes"];
	        this.tool_rejections = source["tool_rejections"];
	        this.duration_ms = source["duration_ms"];
	    }
	}
	export class ResearchRequest {
	    id: string;
	    stage: string;
	    candidate: string;
	    status: string;
	    input_bytes: number;
	    output_reservation: number;
	    output_bytes: number;
	    duration_ms: number;
	    input_digest: string;
	    response_digest?: string;
	    error?: string;
	    synthetic_usage: boolean;
	    provider_prompt_tokens?: number;
	    provider_completion_tokens?: number;
	    started_at: time.Time;
	
	    static createFrom(source: any = {}) {
	        return new ResearchRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.stage = source["stage"];
	        this.candidate = source["candidate"];
	        this.status = source["status"];
	        this.input_bytes = source["input_bytes"];
	        this.output_reservation = source["output_reservation"];
	        this.output_bytes = source["output_bytes"];
	        this.duration_ms = source["duration_ms"];
	        this.input_digest = source["input_digest"];
	        this.response_digest = source["response_digest"];
	        this.error = source["error"];
	        this.synthetic_usage = source["synthetic_usage"];
	        this.provider_prompt_tokens = source["provider_prompt_tokens"];
	        this.provider_completion_tokens = source["provider_completion_tokens"];
	        this.started_at = this.convertValues(source["started_at"], time.Time);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ResearchBudget {
	    max_model_requests: number;
	    max_input_tokens: number;
	    max_output_tokens: number;
	    max_cost_usd: number;
	    max_variants: number;
	    max_repairs: number;
	    wall_seconds: number;
	    max_concurrent_trials: number;
	
	    static createFrom(source: any = {}) {
	        return new ResearchBudget(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.max_model_requests = source["max_model_requests"];
	        this.max_input_tokens = source["max_input_tokens"];
	        this.max_output_tokens = source["max_output_tokens"];
	        this.max_cost_usd = source["max_cost_usd"];
	        this.max_variants = source["max_variants"];
	        this.max_repairs = source["max_repairs"];
	        this.wall_seconds = source["wall_seconds"];
	        this.max_concurrent_trials = source["max_concurrent_trials"];
	    }
	}
	export class ResearchHypothesis {
	    id: string;
	    rationale: string;
	    expected_outcome: string;
	    source_references: string[];
	    acceptance_criteria: string;
	
	    static createFrom(source: any = {}) {
	        return new ResearchHypothesis(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.rationale = source["rationale"];
	        this.expected_outcome = source["expected_outcome"];
	        this.source_references = source["source_references"];
	        this.acceptance_criteria = source["acceptance_criteria"];
	    }
	}
	export class GenerationCandidate {
	    hypotheses: ResearchHypothesis[];
	    files: Record<string, string>;
	    rationale: string;
	
	    static createFrom(source: any = {}) {
	        return new GenerationCandidate(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.hypotheses = this.convertValues(source["hypotheses"], ResearchHypothesis);
	        this.files = source["files"];
	        this.rationale = source["rationale"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class GenerationState {
	    provider?: string;
	    actual_model?: string;
	    http_status?: number;
	    http_duration_ms?: number;
	    request_bytes?: number;
	    response_bytes?: number;
	    response_validity?: string;
	    candidate_validity?: string;
	    estimated_prompt_tokens?: number;
	    estimate_method?: string;
	    cost_policy?: string;
	    billed_cost_status?: string;
	    status: string;
	    capability: string;
	    execution_authority: string;
	    grant_digest?: string;
	    candidate?: GenerationCandidate;
	    diff?: string;
	    diff_digest?: string;
	    request_id?: string;
	    usage_kind: string;
	    prompt_tokens?: number;
	    completion_tokens?: number;
	    cost_micros?: number;
	    error?: string;
	
	    static createFrom(source: any = {}) {
	        return new GenerationState(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.provider = source["provider"];
	        this.actual_model = source["actual_model"];
	        this.http_status = source["http_status"];
	        this.http_duration_ms = source["http_duration_ms"];
	        this.request_bytes = source["request_bytes"];
	        this.response_bytes = source["response_bytes"];
	        this.response_validity = source["response_validity"];
	        this.candidate_validity = source["candidate_validity"];
	        this.estimated_prompt_tokens = source["estimated_prompt_tokens"];
	        this.estimate_method = source["estimate_method"];
	        this.cost_policy = source["cost_policy"];
	        this.billed_cost_status = source["billed_cost_status"];
	        this.status = source["status"];
	        this.capability = source["capability"];
	        this.execution_authority = source["execution_authority"];
	        this.grant_digest = source["grant_digest"];
	        this.candidate = this.convertValues(source["candidate"], GenerationCandidate);
	        this.diff = source["diff"];
	        this.diff_digest = source["diff_digest"];
	        this.request_id = source["request_id"];
	        this.usage_kind = source["usage_kind"];
	        this.prompt_tokens = source["prompt_tokens"];
	        this.completion_tokens = source["completion_tokens"];
	        this.cost_micros = source["cost_micros"];
	        this.error = source["error"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ResearchState {
	    generation?: GenerationState;
	    duration_ms?: number;
	    task: string;
	    objective: string;
	    mode: string;
	    transport: string;
	    model: string;
	    status: string;
	    budget: ResearchBudget;
	    requests: ResearchRequest[];
	    hypotheses: ResearchHypothesis[];
	    attempts: ResearchAttempt[];
	    repairs_used: number;
	    input_bytes_reserved: number;
	    output_tokens_reserved: number;
	    started_at: time.Time;
	    deadline: time.Time;
	    order_seed: number;
	    trial_order: string[];
	    error?: string;
	    isolation: string;
	    token_accounting: string;
	
	    static createFrom(source: any = {}) {
	        return new ResearchState(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.generation = this.convertValues(source["generation"], GenerationState);
	        this.duration_ms = source["duration_ms"];
	        this.task = source["task"];
	        this.objective = source["objective"];
	        this.mode = source["mode"];
	        this.transport = source["transport"];
	        this.model = source["model"];
	        this.status = source["status"];
	        this.budget = this.convertValues(source["budget"], ResearchBudget);
	        this.requests = this.convertValues(source["requests"], ResearchRequest);
	        this.hypotheses = this.convertValues(source["hypotheses"], ResearchHypothesis);
	        this.attempts = this.convertValues(source["attempts"], ResearchAttempt);
	        this.repairs_used = source["repairs_used"];
	        this.input_bytes_reserved = source["input_bytes_reserved"];
	        this.output_tokens_reserved = source["output_tokens_reserved"];
	        this.started_at = this.convertValues(source["started_at"], time.Time);
	        this.deadline = this.convertValues(source["deadline"], time.Time);
	        this.order_seed = source["order_seed"];
	        this.trial_order = source["trial_order"];
	        this.error = source["error"];
	        this.isolation = source["isolation"];
	        this.token_accounting = source["token_accounting"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Experiment {
	    target_files?: string[];
	    module_name?: string;
	    research?: ResearchState;
	    skill_verification?: SkillExecutionBinding;
	    version: number;
	    id: string;
	    hypothesis: string;
	    kind: string;
	    status: string;
	    revision: number;
	    baseline: agent.BaselineReference;
	    parent_source: Manifest;
	    oracle: capabilities.CommonOracleConfig;
	    oracle_digest: string;
	    variants: Variant[];
	    trials: Trial[];
	    mutation_receipts: agent.ExecutionReceipt[];
	    canceled: boolean;
	    archived: boolean;
	    reviewed: boolean;
	    review_note?: string;
	    decision: Decision;
	    error?: string;
	    checksum: string;
	    host_seal?: string;
	
	    static createFrom(source: any = {}) {
	        return new Experiment(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.target_files = source["target_files"];
	        this.module_name = source["module_name"];
	        this.research = this.convertValues(source["research"], ResearchState);
	        this.skill_verification = this.convertValues(source["skill_verification"], SkillExecutionBinding);
	        this.version = source["version"];
	        this.id = source["id"];
	        this.hypothesis = source["hypothesis"];
	        this.kind = source["kind"];
	        this.status = source["status"];
	        this.revision = source["revision"];
	        this.baseline = this.convertValues(source["baseline"], agent.BaselineReference);
	        this.parent_source = this.convertValues(source["parent_source"], Manifest);
	        this.oracle = this.convertValues(source["oracle"], capabilities.CommonOracleConfig);
	        this.oracle_digest = source["oracle_digest"];
	        this.variants = this.convertValues(source["variants"], Variant);
	        this.trials = this.convertValues(source["trials"], Trial);
	        this.mutation_receipts = this.convertValues(source["mutation_receipts"], agent.ExecutionReceipt);
	        this.canceled = source["canceled"];
	        this.archived = source["archived"];
	        this.reviewed = source["reviewed"];
	        this.review_note = source["review_note"];
	        this.decision = this.convertValues(source["decision"], Decision);
	        this.error = source["error"];
	        this.checksum = source["checksum"];
	        this.host_seal = source["host_seal"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	export class GenerationRouteInfo {
	    id: string;
	    provider: string;
	    model: string;
	    version: string;
	    endpoint: string;
	    revision: string;
	    max_output_tokens: number;
	    evidence_kind: string;
	
	    static createFrom(source: any = {}) {
	        return new GenerationRouteInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.provider = source["provider"];
	        this.model = source["model"];
	        this.version = source["version"];
	        this.endpoint = source["endpoint"];
	        this.revision = source["revision"];
	        this.max_output_tokens = source["max_output_tokens"];
	        this.evidence_kind = source["evidence_kind"];
	    }
	}
	
	export class LiveAdmissionProposal {
	    cost_policy?: string;
	    risk_disclosure?: string;
	    route_id?: string;
	    request_id?: string;
	    request_endpoint_digest?: string;
	    fallback_policy?: string;
	    model_version?: string;
	    route_digest?: string;
	    intent_digest?: string;
	    experiment_id: string;
	    task_id: string;
	    provider: string;
	    model: string;
	    transport: string;
	    baseline: string;
	    source: string;
	    oracle: string;
	    targets: string[];
	    profile: string;
	    budget: ResearchBudget;
	    max_spend_micros: number;
	    revision: number;
	    expires_at: time.Time;
	    digest: string;
	    boundary: BoundaryDecision;
	    provider_status: string;
	    pricing_status: string;
	    approval_status: string;
	
	    static createFrom(source: any = {}) {
	        return new LiveAdmissionProposal(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.cost_policy = source["cost_policy"];
	        this.risk_disclosure = source["risk_disclosure"];
	        this.route_id = source["route_id"];
	        this.request_id = source["request_id"];
	        this.request_endpoint_digest = source["request_endpoint_digest"];
	        this.fallback_policy = source["fallback_policy"];
	        this.model_version = source["model_version"];
	        this.route_digest = source["route_digest"];
	        this.intent_digest = source["intent_digest"];
	        this.experiment_id = source["experiment_id"];
	        this.task_id = source["task_id"];
	        this.provider = source["provider"];
	        this.model = source["model"];
	        this.transport = source["transport"];
	        this.baseline = source["baseline"];
	        this.source = source["source"];
	        this.oracle = source["oracle"];
	        this.targets = source["targets"];
	        this.profile = source["profile"];
	        this.budget = this.convertValues(source["budget"], ResearchBudget);
	        this.max_spend_micros = source["max_spend_micros"];
	        this.revision = source["revision"];
	        this.expires_at = this.convertValues(source["expires_at"], time.Time);
	        this.digest = source["digest"];
	        this.boundary = this.convertValues(source["boundary"], BoundaryDecision);
	        this.provider_status = source["provider_status"];
	        this.pricing_status = source["pricing_status"];
	        this.approval_status = source["approval_status"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	
	
	
	
	
	export class ResearchWorkerAssessment {
	    status: string;
	    filesystem: string;
	    network: string;
	    process: string;
	    desktop: string;
	    quotas: string;
	    tree_termination: string;
	    workspace_lifecycle: string;
	    evidence_integrity: string;
	    reason: string;
	
	    static createFrom(source: any = {}) {
	        return new ResearchWorkerAssessment(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.status = source["status"];
	        this.filesystem = source["filesystem"];
	        this.network = source["network"];
	        this.process = source["process"];
	        this.desktop = source["desktop"];
	        this.quotas = source["quotas"];
	        this.tree_termination = source["tree_termination"];
	        this.workspace_lifecycle = source["workspace_lifecycle"];
	        this.evidence_integrity = source["evidence_integrity"];
	        this.reason = source["reason"];
	    }
	}
	
	

}

export namespace extensions {
	
	export class Manifest {
	    name: string;
	    title?: string;
	    repo: string;
	    sha: string;
	    subdir?: string;
	    version?: string;
	    description?: string;
	    maintainer?: string;
	    tier?: string;
	    category?: string;
	    docsUrl?: string;
	    requiresEnv?: string[];
	
	    static createFrom(source: any = {}) {
	        return new Manifest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.title = source["title"];
	        this.repo = source["repo"];
	        this.sha = source["sha"];
	        this.subdir = source["subdir"];
	        this.version = source["version"];
	        this.description = source["description"];
	        this.maintainer = source["maintainer"];
	        this.tier = source["tier"];
	        this.category = source["category"];
	        this.docsUrl = source["docsUrl"];
	        this.requiresEnv = source["requiresEnv"];
	    }
	}
	export class State {
	    manifest: Manifest;
	    enabled: boolean;
	    root: string;
	    servers?: string[];
	    skills?: string[];
	    warnings?: string[];
	
	    static createFrom(source: any = {}) {
	        return new State(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.manifest = this.convertValues(source["manifest"], Manifest);
	        this.enabled = source["enabled"];
	        this.root = source["root"];
	        this.servers = source["servers"];
	        this.skills = source["skills"];
	        this.warnings = source["warnings"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace impact {
	
	export class LivingEdge {
	    source: string;
	    target: string;
	    type: string;
	    evidence: Location;
	    method: string;
	    confidence: string;
	    sourceFingerprint: string;
	    snapshotId: string;
	    heuristic: boolean;
	    provenance: string;
	
	    static createFrom(source: any = {}) {
	        return new LivingEdge(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.source = source["source"];
	        this.target = source["target"];
	        this.type = source["type"];
	        this.evidence = this.convertValues(source["evidence"], Location);
	        this.method = source["method"];
	        this.confidence = source["confidence"];
	        this.sourceFingerprint = source["sourceFingerprint"];
	        this.snapshotId = source["snapshotId"];
	        this.heuristic = source["heuristic"];
	        this.provenance = source["provenance"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Test {
	    id: string;
	    name: string;
	    package: string;
	    directory: string;
	    moduleDir: string;
	    file: string;
	    line: number;
	    relation: string;
	    reason: string;
	    status: string;
	
	    static createFrom(source: any = {}) {
	        return new Test(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.package = source["package"];
	        this.directory = source["directory"];
	        this.moduleDir = source["moduleDir"];
	        this.file = source["file"];
	        this.line = source["line"];
	        this.relation = source["relation"];
	        this.reason = source["reason"];
	        this.status = source["status"];
	    }
	}
	export class Location {
	    file: string;
	    line: number;
	    column: number;
	    endLine: number;
	
	    static createFrom(source: any = {}) {
	        return new Location(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.file = source["file"];
	        this.line = source["line"];
	        this.column = source["column"];
	        this.endLine = source["endLine"];
	    }
	}
	export class LivingNode {
	    id: string;
	    kind: string;
	    name: string;
	    package: string;
	    location: Location;
	    relation: string;
	    depth: number;
	    sourceFingerprint: string;
	    snapshotId: string;
	    generated?: boolean;
	    provenance: string;
	
	    static createFrom(source: any = {}) {
	        return new LivingNode(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.kind = source["kind"];
	        this.name = source["name"];
	        this.package = source["package"];
	        this.location = this.convertValues(source["location"], Location);
	        this.relation = source["relation"];
	        this.depth = source["depth"];
	        this.sourceFingerprint = source["sourceFingerprint"];
	        this.snapshotId = source["snapshotId"];
	        this.generated = source["generated"];
	        this.provenance = source["provenance"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class IndexTimings {
	    scanMs: number;
	    cacheCheckMs: number;
	    parseMs: number;
	    typeCheckMs: number;
	    graphBuildMs: number;
	    totalMs: number;
	
	    static createFrom(source: any = {}) {
	        return new IndexTimings(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.scanMs = source["scanMs"];
	        this.cacheCheckMs = source["cacheCheckMs"];
	        this.parseMs = source["parseMs"];
	        this.typeCheckMs = source["typeCheckMs"];
	        this.graphBuildMs = source["graphBuildMs"];
	        this.totalMs = source["totalMs"];
	    }
	}
	export class IndexMetadata {
	    workspace: string;
	    workspaceGeneration: number;
	    diskSnapshotId: string;
	    effectiveSnapshotId: string;
	    mode: string;
	    dirtyFiles: string[];
	    filesIndexed: number;
	    reparsedFiles: number;
	    cachedFiles: number;
	    invalidatedFiles: number;
	    nodeCount: number;
	    edgeCount: number;
	    partialTypeInfo: boolean;
	    complete: boolean;
	    truncated: boolean;
	    indexedAt: time.Time;
	    durationMs: number;
	    timings: IndexTimings;
	    warnings: string[];
	    diagnostics: string[];
	
	    static createFrom(source: any = {}) {
	        return new IndexMetadata(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.workspace = source["workspace"];
	        this.workspaceGeneration = source["workspaceGeneration"];
	        this.diskSnapshotId = source["diskSnapshotId"];
	        this.effectiveSnapshotId = source["effectiveSnapshotId"];
	        this.mode = source["mode"];
	        this.dirtyFiles = source["dirtyFiles"];
	        this.filesIndexed = source["filesIndexed"];
	        this.reparsedFiles = source["reparsedFiles"];
	        this.cachedFiles = source["cachedFiles"];
	        this.invalidatedFiles = source["invalidatedFiles"];
	        this.nodeCount = source["nodeCount"];
	        this.edgeCount = source["edgeCount"];
	        this.partialTypeInfo = source["partialTypeInfo"];
	        this.complete = source["complete"];
	        this.truncated = source["truncated"];
	        this.indexedAt = this.convertValues(source["indexedAt"], time.Time);
	        this.durationMs = source["durationMs"];
	        this.timings = this.convertValues(source["timings"], IndexTimings);
	        this.warnings = source["warnings"];
	        this.diagnostics = source["diagnostics"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class AffectedReport {
	    metadata: IndexMetadata;
	    seeds: LivingNode[];
	    guaranteedStatic: LivingNode[];
	    heuristicAffected: LivingNode[];
	    affectedFiles: string[];
	    relatedTests: Test[];
	    edges: LivingEdge[];
	    truncated: boolean;
	
	    static createFrom(source: any = {}) {
	        return new AffectedReport(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.metadata = this.convertValues(source["metadata"], IndexMetadata);
	        this.seeds = this.convertValues(source["seeds"], LivingNode);
	        this.guaranteedStatic = this.convertValues(source["guaranteedStatic"], LivingNode);
	        this.heuristicAffected = this.convertValues(source["heuristicAffected"], LivingNode);
	        this.affectedFiles = source["affectedFiles"];
	        this.relatedTests = this.convertValues(source["relatedTests"], Test);
	        this.edges = this.convertValues(source["edges"], LivingEdge);
	        this.truncated = source["truncated"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Unresolved {
	    name: string;
	    reason: string;
	    location: Location;
	
	    static createFrom(source: any = {}) {
	        return new Unresolved(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.reason = source["reason"];
	        this.location = this.convertValues(source["location"], Location);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class CallersReport {
	    metadata: IndexMetadata;
	    symbol: LivingNode;
	    directCallers: LivingEdge[];
	    directCallees: LivingEdge[];
	    heuristicInterfaceCalls: LivingEdge[];
	    interfaceImplementations: LivingEdge[];
	    dynamicUnresolved: Unresolved[];
	
	    static createFrom(source: any = {}) {
	        return new CallersReport(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.metadata = this.convertValues(source["metadata"], IndexMetadata);
	        this.symbol = this.convertValues(source["symbol"], LivingNode);
	        this.directCallers = this.convertValues(source["directCallers"], LivingEdge);
	        this.directCallees = this.convertValues(source["directCallees"], LivingEdge);
	        this.heuristicInterfaceCalls = this.convertValues(source["heuristicInterfaceCalls"], LivingEdge);
	        this.interfaceImplementations = this.convertValues(source["interfaceImplementations"], LivingEdge);
	        this.dynamicUnresolved = this.convertValues(source["dynamicUnresolved"], Unresolved);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class DependencyGraph {
	    metadata: IndexMetadata;
	    root: LivingNode;
	    nodes: LivingNode[];
	    edges: LivingEdge[];
	    total: number;
	    truncated: boolean;
	
	    static createFrom(source: any = {}) {
	        return new DependencyGraph(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.metadata = this.convertValues(source["metadata"], IndexMetadata);
	        this.root = this.convertValues(source["root"], LivingNode);
	        this.nodes = this.convertValues(source["nodes"], LivingNode);
	        this.edges = this.convertValues(source["edges"], LivingEdge);
	        this.total = source["total"];
	        this.truncated = source["truncated"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class DirtyDraft {
	    file: string;
	    content: string;
	    hash: string;
	
	    static createFrom(source: any = {}) {
	        return new DirtyDraft(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.file = source["file"];
	        this.content = source["content"];
	        this.hash = source["hash"];
	    }
	}
	export class Edge {
	    source: string;
	    target: string;
	    type: string;
	    evidence: Location;
	    method: string;
	    confidence: string;
	
	    static createFrom(source: any = {}) {
	        return new Edge(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.source = source["source"];
	        this.target = source["target"];
	        this.type = source["type"];
	        this.evidence = this.convertValues(source["evidence"], Location);
	        this.method = source["method"];
	        this.confidence = source["confidence"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ExecutionReceipt {
	    evidence?: capabilities.EvidenceRecord[];
	    taskId: string;
	    command: string;
	    directory: string;
	    exitCode?: number;
	    done: boolean;
	    canceled: boolean;
	    output: string;
	    outputPath: string;
	    truncated: boolean;
	    error: string;
	
	    static createFrom(source: any = {}) {
	        return new ExecutionReceipt(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.evidence = this.convertValues(source["evidence"], capabilities.EvidenceRecord);
	        this.taskId = source["taskId"];
	        this.command = source["command"];
	        this.directory = source["directory"];
	        this.exitCode = source["exitCode"];
	        this.done = source["done"];
	        this.canceled = source["canceled"];
	        this.output = source["output"];
	        this.outputPath = source["outputPath"];
	        this.truncated = source["truncated"];
	        this.error = source["error"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	
	export class LivingIndexSummary {
	    metadata: IndexMetadata;
	    changedFiles: string[];
	    changedSymbols: LivingNode[];
	    unresolved: Unresolved[];
	
	    static createFrom(source: any = {}) {
	        return new LivingIndexSummary(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.metadata = this.convertValues(source["metadata"], IndexMetadata);
	        this.changedFiles = source["changedFiles"];
	        this.changedSymbols = this.convertValues(source["changedSymbols"], LivingNode);
	        this.unresolved = this.convertValues(source["unresolved"], Unresolved);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	export class Node {
	    id: string;
	    kind: string;
	    name: string;
	    package: string;
	    location: Location;
	    relation: string;
	    depth: number;
	
	    static createFrom(source: any = {}) {
	        return new Node(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.kind = source["kind"];
	        this.name = source["name"];
	        this.package = source["package"];
	        this.location = this.convertValues(source["location"], Location);
	        this.relation = source["relation"];
	        this.depth = source["depth"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ReferenceReport {
	    metadata: IndexMetadata;
	    symbol: LivingNode;
	    staticReferences: LivingEdge[];
	    heuristicCandidates: LivingEdge[];
	    dynamicUnresolved: Unresolved[];
	
	    static createFrom(source: any = {}) {
	        return new ReferenceReport(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.metadata = this.convertValues(source["metadata"], IndexMetadata);
	        this.symbol = this.convertValues(source["symbol"], LivingNode);
	        this.staticReferences = this.convertValues(source["staticReferences"], LivingEdge);
	        this.heuristicCandidates = this.convertValues(source["heuristicCandidates"], LivingEdge);
	        this.dynamicUnresolved = this.convertValues(source["dynamicUnresolved"], Unresolved);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class RelationshipExplanation {
	    metadata: IndexMetadata;
	    source: LivingNode;
	    target: LivingNode;
	    connected: boolean;
	    guaranteed: boolean;
	    heuristic: boolean;
	    pathEdges: LivingEdge[];
	    pathNodes: LivingNode[];
	    explanation: string;
	
	    static createFrom(source: any = {}) {
	        return new RelationshipExplanation(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.metadata = this.convertValues(source["metadata"], IndexMetadata);
	        this.source = this.convertValues(source["source"], LivingNode);
	        this.target = this.convertValues(source["target"], LivingNode);
	        this.connected = source["connected"];
	        this.guaranteed = source["guaranteed"];
	        this.heuristic = source["heuristic"];
	        this.pathEdges = this.convertValues(source["pathEdges"], LivingEdge);
	        this.pathNodes = this.convertValues(source["pathNodes"], LivingNode);
	        this.explanation = source["explanation"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Request {
	    id: string;
	    workspace: string;
	    file: string;
	    scope: string;
	    line: number;
	    column: number;
	    selection: string;
	    editorDirty: boolean;
	    snapshotId: string;
	    maxDepth: number;
	    maxNodes: number;
	
	    static createFrom(source: any = {}) {
	        return new Request(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.workspace = source["workspace"];
	        this.file = source["file"];
	        this.scope = source["scope"];
	        this.line = source["line"];
	        this.column = source["column"];
	        this.selection = source["selection"];
	        this.editorDirty = source["editorDirty"];
	        this.snapshotId = source["snapshotId"];
	        this.maxDepth = source["maxDepth"];
	        this.maxNodes = source["maxNodes"];
	    }
	}
	export class Snapshot {
	    id: string;
	    mode: string;
	    analyzedAt: time.Time;
	    fileHash: string;
	    editorDirty: boolean;
	    stale: boolean;
	    complete: boolean;
	    files: number;
	    bytes: number;
	
	    static createFrom(source: any = {}) {
	        return new Snapshot(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.mode = source["mode"];
	        this.analyzedAt = this.convertValues(source["analyzedAt"], time.Time);
	        this.fileHash = source["fileHash"];
	        this.editorDirty = source["editorDirty"];
	        this.stale = source["stale"];
	        this.complete = source["complete"];
	        this.files = source["files"];
	        this.bytes = source["bytes"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Result {
	    id: string;
	    workspace: string;
	    target: Node;
	    snapshot: Snapshot;
	    nodes: Node[];
	    edges: Edge[];
	    tests: Test[];
	    warnings: string[];
	    unresolved: Unresolved[];
	    diagnostics: string[];
	    durationMs: number;
	    truncated: boolean;
	    directCallers: number;
	    references: number;
	
	    static createFrom(source: any = {}) {
	        return new Result(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.workspace = source["workspace"];
	        this.target = this.convertValues(source["target"], Node);
	        this.snapshot = this.convertValues(source["snapshot"], Snapshot);
	        this.nodes = this.convertValues(source["nodes"], Node);
	        this.edges = this.convertValues(source["edges"], Edge);
	        this.tests = this.convertValues(source["tests"], Test);
	        this.warnings = source["warnings"];
	        this.unresolved = this.convertValues(source["unresolved"], Unresolved);
	        this.diagnostics = source["diagnostics"];
	        this.durationMs = source["durationMs"];
	        this.truncated = source["truncated"];
	        this.directCallers = source["directCallers"];
	        this.references = source["references"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class RunRequest {
	    id: string;
	    analysisId: string;
	    snapshotId: string;
	    testIds: string[];
	    timeoutSeconds: number;
	
	    static createFrom(source: any = {}) {
	        return new RunRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.analysisId = source["analysisId"];
	        this.snapshotId = source["snapshotId"];
	        this.testIds = source["testIds"];
	        this.timeoutSeconds = source["timeoutSeconds"];
	    }
	}
	export class RunResult {
	    id: string;
	    snapshotId: string;
	    status: string;
	    tests: Test[];
	    receipts: ExecutionReceipt[];
	    stale: boolean;
	    startedAt: time.Time;
	    durationMs: number;
	    warnings: string[];
	
	    static createFrom(source: any = {}) {
	        return new RunResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.snapshotId = source["snapshotId"];
	        this.status = source["status"];
	        this.tests = this.convertValues(source["tests"], Test);
	        this.receipts = this.convertValues(source["receipts"], ExecutionReceipt);
	        this.stale = source["stale"];
	        this.startedAt = this.convertValues(source["startedAt"], time.Time);
	        this.durationMs = source["durationMs"];
	        this.warnings = source["warnings"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class StaleIndexReport {
	    stale: boolean;
	    workspace: string;
	    workspaceGeneration: number;
	    indexedSnapshotId: string;
	    currentDiskSnapshotId: string;
	    modifiedFiles?: string[];
	    addedFiles?: string[];
	    removedFiles?: string[];
	    checkedAt: time.Time;
	
	    static createFrom(source: any = {}) {
	        return new StaleIndexReport(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.stale = source["stale"];
	        this.workspace = source["workspace"];
	        this.workspaceGeneration = source["workspaceGeneration"];
	        this.indexedSnapshotId = source["indexedSnapshotId"];
	        this.currentDiskSnapshotId = source["currentDiskSnapshotId"];
	        this.modifiedFiles = source["modifiedFiles"];
	        this.addedFiles = source["addedFiles"];
	        this.removedFiles = source["removedFiles"];
	        this.checkedAt = this.convertValues(source["checkedAt"], time.Time);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SymbolDetailResult {
	    metadata: IndexMetadata;
	    symbol: LivingNode;
	    references: ReferenceReport;
	    callers: CallersReport;
	    graph: DependencyGraph;
	    affected: AffectedReport;
	    relevantTests: Test[];
	
	    static createFrom(source: any = {}) {
	        return new SymbolDetailResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.metadata = this.convertValues(source["metadata"], IndexMetadata);
	        this.symbol = this.convertValues(source["symbol"], LivingNode);
	        this.references = this.convertValues(source["references"], ReferenceReport);
	        this.callers = this.convertValues(source["callers"], CallersReport);
	        this.graph = this.convertValues(source["graph"], DependencyGraph);
	        this.affected = this.convertValues(source["affected"], AffectedReport);
	        this.relevantTests = this.convertValues(source["relevantTests"], Test);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SymbolSearchResult {
	    metadata: IndexMetadata;
	    query: string;
	    matches: LivingNode[];
	    truncated: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SymbolSearchResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.metadata = this.convertValues(source["metadata"], IndexMetadata);
	        this.query = source["query"];
	        this.matches = this.convertValues(source["matches"], LivingNode);
	        this.truncated = source["truncated"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	

}

export namespace main {
	
	export class EditorBufferReply {
	    buffer: agent.EditorBuffer;
	    conflict?: agent.FileConflict;
	    error?: string;
	
	    static createFrom(source: any = {}) {
	        return new EditorBufferReply(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.buffer = this.convertValues(source["buffer"], agent.EditorBuffer);
	        this.conflict = this.convertValues(source["conflict"], agent.FileConflict);
	        this.error = source["error"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class HarnessRunContext {
	    sessionId: string;
	    workingDirectory: string;
	    telegramChatId: number;
	
	    static createFrom(source: any = {}) {
	        return new HarnessRunContext(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.sessionId = source["sessionId"];
	        this.workingDirectory = source["workingDirectory"];
	        this.telegramChatId = source["telegramChatId"];
	    }
	}
	export class HarnessOverview {
	    activeContexts: HarnessRunContext[];
	    excludedMemories: string[];
	    activeRuns: string[];
	    workspace: string;
	    capturedAt: string;
	    desktopInstalled: boolean;
	    model: string;
	    maxTurns: number;
	    compactionThreshold: number;
	    permission: string;
	    toolCount: number;
	    mcpToolCount: number;
	    availableSkills: number;
	    lessons: string[];
	    preferences: string[];
	    rules: string[];
	    learning: skills.LearningSnapshot;
	    activity: sqlite.HarnessActivity[];
	    warnings: string[];
	
	    static createFrom(source: any = {}) {
	        return new HarnessOverview(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.activeContexts = this.convertValues(source["activeContexts"], HarnessRunContext);
	        this.excludedMemories = source["excludedMemories"];
	        this.activeRuns = source["activeRuns"];
	        this.workspace = source["workspace"];
	        this.capturedAt = source["capturedAt"];
	        this.desktopInstalled = source["desktopInstalled"];
	        this.model = source["model"];
	        this.maxTurns = source["maxTurns"];
	        this.compactionThreshold = source["compactionThreshold"];
	        this.permission = source["permission"];
	        this.toolCount = source["toolCount"];
	        this.mcpToolCount = source["mcpToolCount"];
	        this.availableSkills = source["availableSkills"];
	        this.lessons = source["lessons"];
	        this.preferences = source["preferences"];
	        this.rules = source["rules"];
	        this.learning = this.convertValues(source["learning"], skills.LearningSnapshot);
	        this.activity = this.convertValues(source["activity"], sqlite.HarnessActivity);
	        this.warnings = source["warnings"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class IDEExtensions {
	    workspace: string;
	    catalog: extensions.Manifest[];
	    installed: extensions.State[];
	
	    static createFrom(source: any = {}) {
	        return new IDEExtensions(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.workspace = source["workspace"];
	        this.catalog = this.convertValues(source["catalog"], extensions.Manifest);
	        this.installed = this.convertValues(source["installed"], extensions.State);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class IDETool {
	    name: string;
	    description: string;
	    category: string;
	    parameters: Record<string, any>;
	    requiresAuth: boolean;
	    deferred?: boolean;
	    effects?: string[];
	    enabled: boolean;
	    required: boolean;
	
	    static createFrom(source: any = {}) {
	        return new IDETool(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.description = source["description"];
	        this.category = source["category"];
	        this.parameters = source["parameters"];
	        this.requiresAuth = source["requiresAuth"];
	        this.deferred = source["deferred"];
	        this.effects = source["effects"];
	        this.enabled = source["enabled"];
	        this.required = source["required"];
	    }
	}
	export class IDEToolCatalog {
	    workspace: string;
	    tools: IDETool[];
	
	    static createFrom(source: any = {}) {
	        return new IDEToolCatalog(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.workspace = source["workspace"];
	        this.tools = this.convertValues(source["tools"], IDETool);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ModelRotationConfig {
	    enabled: boolean;
	    disabledModelIds: string[];
	    priorityModelIds: string[];
	
	    static createFrom(source: any = {}) {
	        return new ModelRotationConfig(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	        this.disabledModelIds = source["disabledModelIds"];
	        this.priorityModelIds = source["priorityModelIds"];
	    }
	}
	export class ResearchSessionLink {
	    researchId: string;
	    chatSessionId: string;
	    workspaceRoot?: string;
	    taskId: string;
	    lab: string;
	    toolName: string;
	    status: string;
	    summary: string;
	    experimentId?: string;
	    investigationId?: string;
	    oracleDigest?: string;
	    winner?: string;
	    error?: string;
	    updatedAt: string;
	
	    static createFrom(source: any = {}) {
	        return new ResearchSessionLink(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.researchId = source["researchId"];
	        this.chatSessionId = source["chatSessionId"];
	        this.workspaceRoot = source["workspaceRoot"];
	        this.taskId = source["taskId"];
	        this.lab = source["lab"];
	        this.toolName = source["toolName"];
	        this.status = source["status"];
	        this.summary = source["summary"];
	        this.experimentId = source["experimentId"];
	        this.investigationId = source["investigationId"];
	        this.oracleDigest = source["oracleDigest"];
	        this.winner = source["winner"];
	        this.error = source["error"];
	        this.updatedAt = source["updatedAt"];
	    }
	}
	export class VerifiedCodingApprovalGrant {
	
	
	    static createFrom(source: any = {}) {
	        return new VerifiedCodingApprovalGrant(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	
	    }
	}
	export class VerifiedCodingFileSnapshot {
	    relPath: string;
	    preimageSha256: string;
	    postimageSha256: string;
	    changed: boolean;
	    preimageBytes: number[];
	    postimageBytes: number[];
	
	    static createFrom(source: any = {}) {
	        return new VerifiedCodingFileSnapshot(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.relPath = source["relPath"];
	        this.preimageSha256 = source["preimageSha256"];
	        this.postimageSha256 = source["postimageSha256"];
	        this.changed = source["changed"];
	        this.preimageBytes = source["preimageBytes"];
	        this.postimageBytes = source["postimageBytes"];
	    }
	}
	export class VerifiedCodingWAL {
	    transactionId: string;
	    proposalId: string;
	    operation: string;
	    status: string;
	    filesWritten?: string[];
	    error?: string;
	    updatedAt: string;
	    preimages?: Record<string, string>;
	    postimages?: Record<string, string>;
	
	    static createFrom(source: any = {}) {
	        return new VerifiedCodingWAL(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.transactionId = source["transactionId"];
	        this.proposalId = source["proposalId"];
	        this.operation = source["operation"];
	        this.status = source["status"];
	        this.filesWritten = source["filesWritten"];
	        this.error = source["error"];
	        this.updatedAt = source["updatedAt"];
	        this.preimages = source["preimages"];
	        this.postimages = source["postimages"];
	    }
	}
	export class VerifiedCodingVerification {
	    compilePassed: boolean;
	    compileBoundary?: capabilities.ExecutionBoundaryEvidence;
	    oraclePassed: boolean;
	    oracleExitCode?: number;
	    oracleBoundary?: capabilities.ExecutionBoundaryEvidence;
	    testsObserved?: Record<string, string>;
	    rawOracleOutput?: string;
	    failureReason?: string;
	
	    static createFrom(source: any = {}) {
	        return new VerifiedCodingVerification(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.compilePassed = source["compilePassed"];
	        this.compileBoundary = this.convertValues(source["compileBoundary"], capabilities.ExecutionBoundaryEvidence);
	        this.oraclePassed = source["oraclePassed"];
	        this.oracleExitCode = source["oracleExitCode"];
	        this.oracleBoundary = this.convertValues(source["oracleBoundary"], capabilities.ExecutionBoundaryEvidence);
	        this.testsObserved = source["testsObserved"];
	        this.rawOracleOutput = source["rawOracleOutput"];
	        this.failureReason = source["failureReason"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class VerifiedCodingProposal {
	    version: number;
	    id: string;
	    taskId: string;
	    workspace: string;
	    workspaceGeneration: number;
	    sourceSnapshotId: string;
	    status: string;
	    checkpointId?: string;
	    files: VerifiedCodingFileSnapshot[];
	    dependencyHashes: Record<string, string>;
	    oraclePackage: string;
	    requiredTests?: string[];
	    oracleFileHashes: Record<string, string>;
	    oracleDigest: string;
	    bindingDigest: string;
	    impactSummary: impact.LivingIndexSummary;
	    affectedSymbols?: string[];
	    affectedFiles?: string[];
	    affectedTests?: string[];
	    modelUsed: string;
	    runtimeSessionId: string;
	    receiptRefs?: string[];
	    verification: VerifiedCodingVerification;
	    approvalTokenId?: string;
	    approvalNote?: string;
	    lastTransaction?: VerifiedCodingWAL;
	    createdAt: string;
	    committedAt?: string;
	    rolledBackAt?: string;
	    hostHmac?: string;
	
	    static createFrom(source: any = {}) {
	        return new VerifiedCodingProposal(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.version = source["version"];
	        this.id = source["id"];
	        this.taskId = source["taskId"];
	        this.workspace = source["workspace"];
	        this.workspaceGeneration = source["workspaceGeneration"];
	        this.sourceSnapshotId = source["sourceSnapshotId"];
	        this.status = source["status"];
	        this.checkpointId = source["checkpointId"];
	        this.files = this.convertValues(source["files"], VerifiedCodingFileSnapshot);
	        this.dependencyHashes = source["dependencyHashes"];
	        this.oraclePackage = source["oraclePackage"];
	        this.requiredTests = source["requiredTests"];
	        this.oracleFileHashes = source["oracleFileHashes"];
	        this.oracleDigest = source["oracleDigest"];
	        this.bindingDigest = source["bindingDigest"];
	        this.impactSummary = this.convertValues(source["impactSummary"], impact.LivingIndexSummary);
	        this.affectedSymbols = source["affectedSymbols"];
	        this.affectedFiles = source["affectedFiles"];
	        this.affectedTests = source["affectedTests"];
	        this.modelUsed = source["modelUsed"];
	        this.runtimeSessionId = source["runtimeSessionId"];
	        this.receiptRefs = source["receiptRefs"];
	        this.verification = this.convertValues(source["verification"], VerifiedCodingVerification);
	        this.approvalTokenId = source["approvalTokenId"];
	        this.approvalNote = source["approvalNote"];
	        this.lastTransaction = this.convertValues(source["lastTransaction"], VerifiedCodingWAL);
	        this.createdAt = source["createdAt"];
	        this.committedAt = source["committedAt"];
	        this.rolledBackAt = source["rolledBackAt"];
	        this.hostHmac = source["hostHmac"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class VerifiedCodingRequest {
	    taskId: string;
	    goal: string;
	    targetFiles: string[];
	    oraclePackage: string;
	    requiredTests: string[];
	    impactSeedIds?: string[];
	
	    static createFrom(source: any = {}) {
	        return new VerifiedCodingRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.taskId = source["taskId"];
	        this.goal = source["goal"];
	        this.targetFiles = source["targetFiles"];
	        this.oraclePackage = source["oraclePackage"];
	        this.requiredTests = source["requiredTests"];
	        this.impactSeedIds = source["impactSeedIds"];
	    }
	}
	

}

export namespace mcp {
	
	export class Connector {
	    name: string;
	    description: string;
	    source: string;
	    transport: string;
	    url: string;
	    authType: string;
	
	    static createFrom(source: any = {}) {
	        return new Connector(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.description = source["description"];
	        this.source = source["source"];
	        this.transport = source["transport"];
	        this.url = source["url"];
	        this.authType = source["authType"];
	    }
	}
	export class MCPOAuthConfig {
	    clientId?: string;
	    clientSecret?: string;
	    scopes?: string[];
	    redirectUri?: string;
	
	    static createFrom(source: any = {}) {
	        return new MCPOAuthConfig(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.clientId = source["clientId"];
	        this.clientSecret = source["clientSecret"];
	        this.scopes = source["scopes"];
	        this.redirectUri = source["redirectUri"];
	    }
	}
	export class MCPServerConfig {
	    status?: string;
	    toolCount?: number;
	    name: string;
	    transport?: string;
	    url?: string;
	    headers?: Record<string, string>;
	    oauth?: MCPOAuthConfig;
	    command: string;
	    args: string[];
	    env: Record<string, string>;
	
	    static createFrom(source: any = {}) {
	        return new MCPServerConfig(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.status = source["status"];
	        this.toolCount = source["toolCount"];
	        this.name = source["name"];
	        this.transport = source["transport"];
	        this.url = source["url"];
	        this.headers = source["headers"];
	        this.oauth = this.convertValues(source["oauth"], MCPOAuthConfig);
	        this.command = source["command"];
	        this.args = source["args"];
	        this.env = source["env"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace notch {
	
	export class Settings {
	    enabled: boolean;
	    style: string;
	    width: number;
	    scale: number;
	    popups: boolean;
	    motion: boolean;
	    completionPopups: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Settings(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	        this.style = source["style"];
	        this.width = source["width"];
	        this.scale = source["scale"];
	        this.popups = source["popups"];
	        this.motion = source["motion"];
	        this.completionPopups = source["completionPopups"];
	    }
	}

}

export namespace skills {
	
	export class LearningSkill {
	    name: string;
	    managed: boolean;
	    useCount: number;
	    state: string;
	    pinned: boolean;
	    lastActivity: time.Time;
	    createdAt: time.Time;
	
	    static createFrom(source: any = {}) {
	        return new LearningSkill(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.managed = source["managed"];
	        this.useCount = source["useCount"];
	        this.state = source["state"];
	        this.pinned = source["pinned"];
	        this.lastActivity = this.convertValues(source["lastActivity"], time.Time);
	        this.createdAt = this.convertValues(source["createdAt"], time.Time);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class LearningSnapshot {
	    lastCuration: time.Time;
	    skills: LearningSkill[];
	
	    static createFrom(source: any = {}) {
	        return new LearningSnapshot(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.lastCuration = this.convertValues(source["lastCuration"], time.Time);
	        this.skills = this.convertValues(source["skills"], LearningSkill);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Skill {
	    name: string;
	    description: string;
	    category?: string;
	    conflictsWith?: string[];
	    content: string;
	    path: string;
	
	    static createFrom(source: any = {}) {
	        return new Skill(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.description = source["description"];
	        this.category = source["category"];
	        this.conflictsWith = source["conflictsWith"];
	        this.content = source["content"];
	        this.path = source["path"];
	    }
	}

}

export namespace sqlite {
	
	export class HarnessActivity {
	    id: number;
	    sessionId: string;
	    kind: string;
	    name: string;
	    success: boolean;
	    durationMs: number;
	    count: number;
	    createdAt: string;
	
	    static createFrom(source: any = {}) {
	        return new HarnessActivity(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.sessionId = source["sessionId"];
	        this.kind = source["kind"];
	        this.name = source["name"];
	        this.success = source["success"];
	        this.durationMs = source["durationMs"];
	        this.count = source["count"];
	        this.createdAt = source["createdAt"];
	    }
	}
	export class MessageRecord {
	    id: string;
	    sessionId: string;
	    sender: string;
	    content: string;
	    toolCallsJson: string;
	    timestamp: time.Time;
	
	    static createFrom(source: any = {}) {
	        return new MessageRecord(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.sessionId = source["sessionId"];
	        this.sender = source["sender"];
	        this.content = source["content"];
	        this.toolCallsJson = source["toolCallsJson"];
	        this.timestamp = this.convertValues(source["timestamp"], time.Time);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ModelUsageSummary {
	    provider: string;
	    model: string;
	    requests: number;
	    promptTokens: number;
	    completionTokens: number;
	    totalTokens: number;
	    rateLimitsJson?: string;
	
	    static createFrom(source: any = {}) {
	        return new ModelUsageSummary(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.provider = source["provider"];
	        this.model = source["model"];
	        this.requests = source["requests"];
	        this.promptTokens = source["promptTokens"];
	        this.completionTokens = source["completionTokens"];
	        this.totalTokens = source["totalTokens"];
	        this.rateLimitsJson = source["rateLimitsJson"];
	    }
	}
	export class MultiAIRunRecord {
	    id: string;
	    prompt: string;
	    strategy: string;
	    nodesJson: string;
	    resultsJson: string;
	    synthesis: string;
	    createdAt: time.Time;
	
	    static createFrom(source: any = {}) {
	        return new MultiAIRunRecord(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.prompt = source["prompt"];
	        this.strategy = source["strategy"];
	        this.nodesJson = source["nodesJson"];
	        this.resultsJson = source["resultsJson"];
	        this.synthesis = source["synthesis"];
	        this.createdAt = this.convertValues(source["createdAt"], time.Time);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SessionRecord {
	    id: string;
	    title: string;
	    workspacePath: string;
	    createdAt: time.Time;
	    updatedAt: time.Time;
	
	    static createFrom(source: any = {}) {
	        return new SessionRecord(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.title = source["title"];
	        this.workspacePath = source["workspacePath"];
	        this.createdAt = this.convertValues(source["createdAt"], time.Time);
	        this.updatedAt = this.convertValues(source["updatedAt"], time.Time);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace telegram {
	
	export class GatewayStatus {
	    running: boolean;
	    bot_username?: string;
	    bot_id?: number;
	    connected_at?: time.Time;
	    last_update_id: number;
	    messages_received: number;
	    messages_sent: number;
	    last_error?: string;
	
	    static createFrom(source: any = {}) {
	        return new GatewayStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.running = source["running"];
	        this.bot_username = source["bot_username"];
	        this.bot_id = source["bot_id"];
	        this.connected_at = this.convertValues(source["connected_at"], time.Time);
	        this.last_update_id = source["last_update_id"];
	        this.messages_received = source["messages_received"];
	        this.messages_sent = source["messages_sent"];
	        this.last_error = source["last_error"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace terminal {
	
	export class CronSchedule {
	    id: string;
	    name: string;
	    expression: string;
	    timezone: string;
	    deliveryTarget: string;
	    deliveryPath?: string;
	    oneShot?: boolean;
	    prompt: string;
	    scriptPath?: string;
	    workingDirectory?: string;
	    instructionFiles?: string[];
	    noAgent?: boolean;
	    modelConfigId?: string;
	    skillNames?: string[];
	    contextFrom?: string[];
	    sessionId: string;
	    workspacePath: string;
	    nextRun: time.Time;
	    retryAt?: time.Time;
	    leaseUntil?: time.Time;
	    lastRun?: time.Time;
	    lastError?: string;
	    failureCount?: number;
	    repeatCount?: number;
	    repeatCompleted?: number;
	    enabled: boolean;
	
	    static createFrom(source: any = {}) {
	        return new CronSchedule(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.expression = source["expression"];
	        this.timezone = source["timezone"];
	        this.deliveryTarget = source["deliveryTarget"];
	        this.deliveryPath = source["deliveryPath"];
	        this.oneShot = source["oneShot"];
	        this.prompt = source["prompt"];
	        this.scriptPath = source["scriptPath"];
	        this.workingDirectory = source["workingDirectory"];
	        this.instructionFiles = source["instructionFiles"];
	        this.noAgent = source["noAgent"];
	        this.modelConfigId = source["modelConfigId"];
	        this.skillNames = source["skillNames"];
	        this.contextFrom = source["contextFrom"];
	        this.sessionId = source["sessionId"];
	        this.workspacePath = source["workspacePath"];
	        this.nextRun = this.convertValues(source["nextRun"], time.Time);
	        this.retryAt = this.convertValues(source["retryAt"], time.Time);
	        this.leaseUntil = this.convertValues(source["leaseUntil"], time.Time);
	        this.lastRun = this.convertValues(source["lastRun"], time.Time);
	        this.lastError = source["lastError"];
	        this.failureCount = source["failureCount"];
	        this.repeatCount = source["repeatCount"];
	        this.repeatCompleted = source["repeatCompleted"];
	        this.enabled = source["enabled"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace time {
	
	export class Time {
	
	
	    static createFrom(source: any = {}) {
	        return new Time(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	
	    }
	}

}

