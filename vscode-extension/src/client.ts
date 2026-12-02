import * as vscode from 'vscode';

// The literal API key the VS Code wizard stores for "Local development (no
// API key needed)". The backend accepts it only in development environments
// (see internal/middleware/auth.go localDevKey). Both clients (REST and MCP)
// use it for the self-healing 401 fallback so a stale stored key can never
// block local workflows.
export const LOCAL_DEV_KEY = 'local-dev';

export interface ReviewResult {
    [key: string]: unknown;
    original_prompt?: string;
    main_llm_response?: string;
    deterministic_findings?: Finding[];
    reviewers?: ReviewerOutput[];
    confidence?: ConfidenceScore;
    // Line-anchored accept/reject suggestions (5 roles, 1 LLM call).
    suggestions?: Suggestion[];
    final_output?: string;
    duration?: string;
    summary?: string;
}

export interface Finding {
    severity: string;
    message: string;
    filename: string;
    line: number;
    snippet: string;
    fix: string;
    confidence: number;
    analyzers: string[];
}

export interface ReviewerOutput {
    name: string;
    role: string;
    verdict: string;
    findings: string[];
    suggestions: string[];
    raw_output: string;
}

export interface ConfidenceScore {
    grade: string;
    confidence: number;
    passed: number;
    failed: number;
    warned: number;
    reason: string;
}

export interface Suggestion {
    id: string;
    role: string;           // security | architecture | compliance | cost | red_team | deterministic
    severity: string;       // critical | high | medium | low | info
    line_start: number;     // 1-indexed, inclusive
    line_end: number;       // 1-indexed, inclusive
    message: string;
    replacement?: string;   // exact text to swap in (empty = description only)
    confidence: number;
    corroborated?: boolean; // deterministic engine agreed on a nearby line
}

export interface ScanResult {
    [key: string]: unknown;
    description: string;
    task_type: string;
    scan_result?: {
        findings: Finding[];
        analyzers_run: string[];
        analyzers_skipped: Record<string, string>;
    };
    pipeline_result?: {
        passed: boolean;
        confidence: number;
        layers: { name: string; passed: boolean }[];
    };
    skills_extracted?: unknown[];
    metrics?: Record<string, unknown>;
}

export interface DualEngineResult {
    [key: string]: unknown;
    findings: DualEngineFinding[];
    score: number;
    grade: string;
    engine_stats: {
        deterministic: {
            findings_count: number;
            latency_ms: number;
            engine_errors?: string[];
        };
        llm: {
            findings_count: number;
            latency_ms: number;
            model: string;
            cost: number;
            error?: string;
        };
        total_latency_ms: number;
    };
    summary: string;
    metadata: {
        code_length: number;
        language: string;
        analyzed_at: string;
        corroborated_findings: number;
    };
}

export interface DualEngineFinding {
    rule_id: string;
    engine: string;
    severity: string;
    category: string;
    message: string;
    fix?: string;
    line?: number;
    confidence: number;
    snippet?: string;
}

export class VigilAgentClient {
    private backendUrl: string;
    private extensionContext: vscode.ExtensionContext | undefined;
    // Set once a 401 auth rejection has been healed with the local-dev key.
    // Guards the fallback so it fires at most once per extension session.
    private localDevFallbackUsed = false;
    // Set once a BYOK LLM-key rejection has been healed by retrying without
    // the stored provider key (the backend then uses its own configured key).
    // Guards the fallback so it fires at most once per extension session.
    private llmKeyFallbackUsed = false;

    constructor(backendUrl: string) {
        this.backendUrl = backendUrl.replace(/\/$/, '');
    }

    setContext(ctx: vscode.ExtensionContext): void {
        this.extensionContext = ctx;
    }

    private async getApiKey(): Promise<string> {
        if (this.extensionContext) {
            const secret = await this.extensionContext.secrets.get('vigilagent.apiKey');
            if (secret) {
                return secret;
            }
        }
        // Keys must live in SecretStorage — never in settings.json, which can
        // be committed to source control or synced to other machines.
        throw new Error('VigilAgent API key not configured. Run "VigilAgent: Configure API Keys" from the Command Palette.');
    }

    private async getLLMKey(provider?: string): Promise<string | undefined> {
        return readStoredLLMKey(this.extensionContext, provider);
    }

    private async getSelectedProvider(): Promise<string | undefined> {
        if (this.extensionContext) {
            const stored = await this.extensionContext.secrets.get('vigilagent.selectedProvider');
            if (stored) { return stored; }
        }
        // Fallback to settings.json
        const config = vscode.workspace.getConfiguration('vigilagent');
        return config.get<string>('llmProvider', 'NVIDIA NIM');
    }

    private async getSelectedModel(): Promise<string | undefined> {
        if (this.extensionContext) {
            const stored = await this.extensionContext.secrets.get('vigilagent.selectedModel');
            if (stored) { return stored; }
        }
        // Fallback to settings.json
        const config = vscode.workspace.getConfiguration('vigilagent');
        return config.get<string>('llmModel', 'kimi-k2.6');
    }

    // Base URL for the "custom" OpenAI-compatible provider. The wizard stores
    // it in workspace config (not SecretStorage — it is not a credential), and
    // the backend needs it to route generation to the user's endpoint.
    private async getCustomBaseUrl(): Promise<string | undefined> {
        const config = vscode.workspace.getConfiguration('vigilagent');
        const value = config.get<string>('customBaseUrl', '');
        const trimmed = value?.trim();
        return trimmed || undefined;
    }

    private async request<T>(path: string, body: Record<string, unknown>): Promise<T> {
        // After a 401 heal, every subsequent call uses the local development
        // key directly (the stored secret is known-bad) — mirroring the MCP
        // client, which picks the key at spawn time.
        const apiKey = this.localDevFallbackUsed ? LOCAL_DEV_KEY : await this.getApiKey();
        // After a BYOK LLM-key heal, the stored provider key is known-bad and
        // is dropped so the backend falls back to its own configured key.
        const llmKey = this.llmKeyFallbackUsed ? undefined : await this.getLLMKey();
        const provider = await this.getSelectedProvider();
        const model = await this.getSelectedModel();
        // Never transmit provider API keys over plaintext HTTP outside localhost.
        assertSecureBackendUrl(this.backendUrl);

        const url = `${this.backendUrl}${path}`;

        const headers: Record<string, string> = {
            'Content-Type': 'application/json',
            'Authorization': `Bearer ${apiKey}`,
        };
        // Pass user's LLM key to backend so it can use it for the review pipeline
        if (llmKey) {
            headers['X-LLM-Key'] = llmKey;
        }
        // Pass provider and model so backend routes to the correct LLM
        if (provider) {
            headers['X-LLM-Provider'] = provider;
        }
        if (model) {
            headers['X-LLM-Model'] = model;
        }
        const customBaseUrl = await this.getCustomBaseUrl();
        if (customBaseUrl) {
            headers['X-LLM-Base-URL'] = customBaseUrl;
        }

        const response = await fetch(url, {
            method: 'POST',
            headers,
            body: JSON.stringify(body),
            // A hung backend must not leave the command/chat hanging forever.
            signal: AbortSignal.timeout(15000),
        });

        if (!response.ok) {
            const text = await response.text();
            const err = new Error(`VigilAgent API error (${response.status}): ${text}`);
            // Self-healing 401: mirrors the MCP client's behavior. A stale
            // or foreign stored key is the #1 local-dev failure mode, so
            // when the backend is localhost, retry ONCE with the local-dev
            // key before surfacing the error. Remote backends are never
            // retried — their rejection is meaningful.
            if (this.canHealAuthRejection(err)) {
                this.localDevFallbackUsed = true;
                void vscode.window.showInformationMessage(
                    'VigilAgent: stored API key was rejected by the local backend — retrying with the local development key.'
                );
                // Recurse once: request() now picks local-dev automatically and
                // preserves every header (BYOK, provider, model) and the body.
                // Bounded — the second 401 hits canHealAuthRejection=false.
                return this.request<T>(path, body);
            }
            // Self-healing BYOK: the backend surfaced a provider-key
            // rejection (stale/revoked LLM provider key — e.g. NVIDIA's
            // "Authorization failed"). Retry ONCE without the stored key so
            // the backend uses its own configured providers. Bounded — the
            // second failure hits llmKeyFallbackUsed=true.
            // Unlike the 401 heal, this intentionally applies to remote
            // backends too: a rejected BYOK key can never be fixed by the
            // client, so falling back to the server operator's configured
            // providers is the middleware's purpose regardless of location.
            if (!this.llmKeyFallbackUsed && llmKey && isProviderKeyRejection(text)) {
                this.llmKeyFallbackUsed = true;
                void vscode.window.showInformationMessage(
                    'VigilAgent: stored LLM provider key was rejected by the provider — retrying with the backend\'s configured key.'
                );
                return this.request<T>(path, body);
            }
            throw err;
        }

        return response.json() as Promise<T>;
    }

    // canHealAuthRejection reports whether an error is an auth rejection that
    // is safe to retry with the local-dev key: it must look like a 401, target
    // a localhost backend, and not have been healed already.
    private canHealAuthRejection(err: Error): boolean {
        if (this.localDevFallbackUsed) {
            return false;
        }
        if (!isLocalhostUrl(this.backendUrl)) {
            return false;
        }
        return isAuthRejection(err.message);
    }

    async verify(
        code: string,
        prompt: string,
        language: string,
        filename: string,
        suggestionMode: boolean = true
    ): Promise<ReviewResult> {
        return this.request<ReviewResult>('/api/v1/review', {
            code,
            prompt,
            language,
            filename,
            // Suggestion mode: line-anchored accept/reject suggestions, no
            // auto-rewriting of the code.
            suggestion_mode: suggestionMode,
        });
    }

    async scan(code: string, language: string, filename: string): Promise<ScanResult> {
        return this.request<ScanResult>('/api/v1/middleware/process', {
            description: `static analysis scan of ${filename}`,
            code,
            language,
            filename,
        });
    }

    async dualEngine(code: string, language: string): Promise<DualEngineResult> {
        // Deep-analyze is a protected route (auth required) and the router mounts
        // all v1 routes under /api/v1 — calling /v1/deep-analyze would 404.
        const result = await this.request<DualEngineResult>('/api/v1/deep-analyze', {
            code,
            language,
        });
        // That Go handler never reads X-LLM-Key, so BYOK cannot apply here. If
        // its LLM engine failed, say so instead of showing a silent one-engine
        // scan as if the user's key had been used.
        const llmError = result.engine_stats?.llm?.error;
        if (llmError) {
            void vscode.window.showWarningMessage(
                `VigilAgent: LLM engine unavailable (${llmError}). These results are deterministic-only — your stored LLM key is not used by deep-analyze.`
            );
        }
        return result;
    }

    async process(
        description: string,
        code: string,
        language: string,
        taskType: string
    ): Promise<ScanResult> {
        return this.request<ScanResult>('/api/v1/middleware/process', {
            description,
            code,
            language,
            task_type: taskType,
        });
    }

    /**
     * Records whether a suggestion was accepted or rejected, feeding back into
     * the skill engine for continuous learning.
     */
    async recordSkillOutcome(suggestion: Suggestion, outcome: 'accepted' | 'rejected'): Promise<void> {
        try {
            // This call carries the Bearer key just like request()/healthCheck().
            // Never send it to a remote plaintext HTTP backend.
            assertSecureBackendUrl(this.backendUrl);
            const apiKey = await this.getApiKey();
            const url = `${this.backendUrl}/api/v1/skills/extract`;
            await fetch(url, {
                method: 'POST',
                headers: {
                    'Content-Type': 'application/json',
                    'Authorization': `Bearer ${apiKey}`,
                },
                body: JSON.stringify({
                    finding: {
                        severity: suggestion.severity,
                        message: suggestion.message,
                        line: suggestion.line_start,
                        fix: suggestion.replacement || '',
                    },
                    outcome,
                    skill_id: suggestion.id,
                }),
            });
        } catch {
            // Best effort — don't block the UI on skill learning failures
        }
    }

    async healthCheck(): Promise<boolean> {
        try {
            const apiKey = await this.getApiKey();
            assertSecureBackendUrl(this.backendUrl);
            const response = await fetch(`${this.backendUrl}/api/v1/health`, {
                headers: { 'Authorization': `Bearer ${apiKey}` },
                signal: AbortSignal.timeout(10000),
            });
            return response.ok;
        } catch {
            return false;
        }
    }

    async isConfigured(): Promise<boolean> {
        try {
            await this.getApiKey();
            return true;
        } catch {
            return false;
        }
    }

    // ── Secure AI Gateway methods (Plan-1 controlled generation) ────────────

    // Auth/provider headers every gateway route requires — the proxy rejects an
    // unauthenticated /v1/models with 401, which emptied the chat model picker.
    private async gatewayAuthHeaders(): Promise<Record<string, string>> {
        const apiKey = await this.getApiKey();
        const llmKey = await this.getLLMKey();
        const provider = await this.getSelectedProvider();
        const headers: Record<string, string> = {
            'Content-Type': 'application/json',
            'X-API-Key': apiKey,
        };
        if (llmKey) { headers['X-LLM-Key'] = llmKey; }
        if (provider) { headers['X-LLM-Provider'] = provider; }
        const customBaseUrl = await this.getCustomBaseUrl();
        if (customBaseUrl) { headers['X-LLM-Base-URL'] = customBaseUrl; }
        return headers;
    }

    // listGatewayModels fetches the gateway's model catalog (GET /v1/models).
    async listGatewayModels(gatewayUrl: string): Promise<GatewayModel[]> {
        assertSecureBackendUrl(gatewayUrl);
        try {
            const response = await fetch(`${gatewayUrl.replace(/\/$/, '')}/v1/models`, {
                headers: await this.gatewayAuthHeaders(),
                signal: AbortSignal.timeout(10000),
            });
            if (!response.ok) {
                return [];
            }
            const data = await response.json() as { models?: GatewayModel[] };
            return (data.models || []).filter(m => !m.deprecated);
        } catch {
            return [];
        }
    }

    // chatViaGateway streams a chat request through the Secure AI Gateway's
    // Responses API (/v1/responses, stream:true). The gateway runs the
    // design-stage gate, scans every code block, applies the policy decision
    // (balanced mode: code withheld on a held review), and signs a provenance
    // record — all before the text is returned here.
    //
    // onDelta, when provided, is invoked with each incremental text chunk as
    // it streams off the wire so callers (e.g. the language-model chat
    // provider) can surface partial output while the scan is in flight.
    async chatViaGateway(
        gatewayUrl: string,
        messages: Array<{ role: string; content: string }>,
        model: string,
        onDelta?: (text: string) => void,
        // Caller cancellation (e.g. a VS Code CancellationToken bridged to an
        // AbortSignal) must stop the in-flight request, not merely hide chunks.
        signal?: AbortSignal
    ): Promise<GatewayChatResult> {
        assertSecureBackendUrl(gatewayUrl);

        const headers: Record<string, string> = {
            ...await this.gatewayAuthHeaders(),
            'X-VigilAgent-Mode': 'balanced',
        };

        // Keep the 120s safety timeout alongside caller cancellation.
        const requestSignal = signal
            ? AbortSignal.any([signal, AbortSignal.timeout(120000)])
            : AbortSignal.timeout(120000);

        const response = await fetch(`${gatewayUrl.replace(/\/$/, '')}/v1/responses`, {
            method: 'POST',
            headers,
            body: JSON.stringify({ model, stream: true, input: messages }),
            signal: requestSignal,
        });

        // Headers are available before the SSE body streams.
        const scanId = response.headers.get('X-VigilAgent-Scan-ID') || undefined;
        const provenance = response.headers.get('X-VigilAgent-Provenance') || undefined;
        const designGate = response.headers.get('X-VigilAgent-Design-Gate') || undefined;
        const verdictHdr = response.headers.get('X-VigilAgent-Verdict') || undefined;
        const gradeHdr = response.headers.get('X-VigilAgent-Grade') || undefined;

        if (!response.ok || !response.body) {
            const text = await response.text();
            throw new Error(`Gateway error (${response.status}): ${text}`);
        }

        const reader = response.body.getReader();
        const decoder = new TextDecoder();
        let buffer = '';
        let text = '';
        let failure: string | undefined;
        // Advisory dual-engine verdict the backend sends with response.completed.
        let analysis: GatewayChatResult['vigilagent'];

        const handleLine = (line: string): void => {
            if (!line.startsWith('data: ')) {
                return;
            }
            const payload = line.slice(6).trim();
            if (payload === '[DONE]') {
                return;
            }
            try {
                const evt = JSON.parse(payload) as Record<string, unknown>;
                if (evt.type === 'response.output_text.delta') {
                    const chunk = String(evt.delta || '');
                    text += chunk;
                    if (onDelta && chunk) {
                        onDelta(chunk);
                    }
                } else if (evt.type === 'response.completed') {
                    const resp = evt.response as {
                        output?: Array<{ content?: Array<{ text?: string }> }>;
                        vigilagent?: GatewayChatResult['vigilagent'];
                    };
                    const out = resp.output?.[0]?.content?.[0]?.text;
                    if (typeof out === 'string' && out.length > 0) {
                        text = out; // authoritative full text
                    }
                    // Grade/score/findings count — top level of the event (the
                    // backend also mirrors it under response in older builds).
                    const va = (evt.vigilagent || resp.vigilagent) as GatewayChatResult['vigilagent'] | undefined;
                    if (va) {
                        analysis = va;
                    }
                } else if (evt.type === 'response.failed') {
                    const resp = evt.response as { error?: { message?: string; decision?: string } };
                    failure = resp.error?.message || 'blocked by VigilAgent policy';
                }
            } catch {
                // partial/irrelevant SSE line — ignore
            }
        };

        // eslint-disable-next-line no-constant-condition
        while (true) {
            const { done, value } = await reader.read();
            if (done) {
                break;
            }
            buffer += decoder.decode(value, { stream: true });
            const lines = buffer.split('\n');
            buffer = lines.pop() || '';
            for (const line of lines) {
                handleLine(line.trim());
            }
        }
        if (buffer.trim()) {
            handleLine(buffer.trim());
        }

        if (failure) {
            throw new Error(`VigilAgent blocked the response: ${failure}`);
        }

        // Streamed responses carry the verdict in the event; the JSON path
        // mirrors it in headers — surface whichever the backend sent.
        return {
            text, model, scanId, provenance, designGate,
            vigilagent: analysis ?? (verdictHdr || gradeHdr ? {
                verdict: verdictHdr,
                grade: gradeHdr,
                score: Number(response.headers.get('X-VigilAgent-Score')) || undefined,
                findings_count: Number(response.headers.get('X-VigilAgent-Findings')) || undefined,
            } : undefined),
        };
    }
}

export interface GatewayModel {
    id: string;
    name: string;
    provider: string;
    context_window: number;
    max_output: number;
    capabilities: string[];
    deprecated?: boolean;
}

export interface GatewayChatResult {
    text: string;
    model: string;
    scanId?: string;
    provenance?: string; // verified | unverified | bypassed
    designGate?: string; // passed | constrained
    // Advisory dual-engine verdict (grade/score/findings) from the gateway.
    vigilagent?: {
        verdict?: string;   // pass | warn | block
        grade?: string;     // A-F
        score?: number;     // 0-100
        findings_count?: number;
        corroborated?: number;
        policy?: string;
        scan_id?: string;
        scanners_unavailable?: boolean;
    };
}

// Shared LLM-key resolver used by both the REST client (VigilAgentClient) and
// the MCP client (VigilAgentMcpClient) so provider-key discovery stays in one
// place and cannot drift between the two surfaces.
export async function readStoredLLMKey(
    context: vscode.ExtensionContext | undefined,
    provider?: string
): Promise<string | undefined> {
    if (!context) {
        return undefined;
    }
    // Use the stored provider preference, or try each provider in order
    if (provider) {
        const key = await context.secrets.get(`vigilagent.llmKey.${provider}`);
        if (key) { return key; }
    }
    // Try the stored provider preference
    const storedProvider = await context.secrets.get('vigilagent.selectedProvider');
    if (storedProvider) {
        const key = await context.secrets.get(`vigilagent.llmKey.${storedProvider}`);
        if (key) { return key; }
    }
    // Fallback: try each provider ID in order (must match the IDs the
    // configure wizard stores under, e.g. 'nvidia_nim', not 'NVIDIA NIM').
    const providerIds = ['nvidia_nim', 'openai', 'anthropic', 'gemini', 'mistral', 'groq', 'cohere', 'openrouter', 'custom'];
    for (const p of providerIds) {
        const key = await context.secrets.get(`vigilagent.llmKey.${p}`);
        if (key) { return key; }
    }
    return undefined;
}

// Rejects plain-HTTP backend URLs unless they point at the local machine.
// The extension forwards the user's LLM provider API key to the backend, so
// sending it unencrypted to a remote host would expose it on the wire.
// isLocalhostUrl reports whether a URL points at the local machine. Shared by
// the secure-URL guard (assertSecureBackendUrl) and both clients' 401
// self-healing fallbacks, which may only retry with the local-dev key against
// a localhost backend.
// Node's URL.hostname returns IPv6 addresses WITH brackets ('[::1]'), so strip
// them before comparing.
export function isLocalhostUrl(url: string): boolean {
    try {
        const host = new URL(url).hostname.replace(/^\[|\]$/g, '');
        return host === 'localhost' || host === '127.0.0.1' || host === '::1';
    } catch {
        return false;
    }
}

// validateCustomBaseUrl is the wizard's InputBox validator for the custom
// OpenAI-compatible endpoint. Pure function so it can be unit-tested without
// VS Code. Mirrors assertSecureBackendUrl: https is allowed for any host,
// plain http only for localhost (e.g. a local freellmapi server).
export function validateCustomBaseUrl(value: string): string | undefined {
    const trimmed = value.trim();
    if (!trimmed) {
        return 'Base URL is required for the custom provider';
    }
    let parsed: URL;
    try {
        parsed = new URL(trimmed);
    } catch {
        return 'Enter a valid URL, e.g. http://127.0.0.1:31415/v1';
    }
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
        return 'Base URL must use http or https';
    }
    if (parsed.protocol === 'http:' && !isLocalhostUrl(trimmed)) {
        return 'Plain HTTP is only allowed for localhost — use https:// for remote endpoints';
    }
    return undefined;
}

// isAuthRejection reports whether an error/body text looks like a backend auth
// rejection. Covers both the API-key path (AUTH_011 "invalid API key") and the
// JWT-fallback path (AUTH_003 "invalid or expired token") — the two shapes a
// stale or foreign stored key produces against a local backend.
// isProviderKeyRejection reports whether a backend error body indicates the
// LLM provider itself rejected the passed API key (stale/revoked key) rather
// than a code-level pipeline failure. Mirrors internal/mcp's
// isProviderKeyRejection so the REST client heals exactly like the MCP server.
// Matches the error shapes of the major providers: NVIDIA NIM (403
// Authorization failed), OpenAI (Incorrect API key provided), Anthropic
// (invalid x-api-key), Gemini (API key not valid), NVIDIA model-access 403s
// ("does not exist or you do not have access"), and generic 401/403s.
// Deliberately NOT matched: "invalid API key" / "authentication failed" —
// those also describe the BACKEND's own Bearer-auth rejection (AUTH_011),
// which the 401 self-heal handles instead.
export function isProviderKeyRejection(text: string): boolean {
    const msg = text.toLowerCase();
    return (
        msg.includes('authorization failed') ||
        msg.includes('incorrect api key') ||
        msg.includes('invalid x-api-key') ||
        msg.includes('api key not valid') ||
        msg.includes('do not have access') ||
        msg.includes('does not exist or you do not have access') ||
        msg.includes('model not found') ||
        msg.includes('status code: 401') ||
        msg.includes('status code: 403') ||
        msg.includes('returned status 401') ||
        msg.includes('returned status 403') ||
        msg.includes('"status":401') ||
        msg.includes('"status":403')
    );
}

export function isAuthRejection(text: string): boolean {
    const msg = text.toLowerCase();
    return (
        msg.includes('401') ||
        msg.includes('auth_003') ||
        msg.includes('auth_011') ||
        msg.includes('invalid or expired token') ||
        msg.includes('unauthorized') ||
        msg.includes('invalid api key')
    );
}

function assertSecureBackendUrl(backendUrl: string): void {
    let parsed: URL;
    try {
        parsed = new URL(backendUrl);
    } catch {
        throw new Error(`Invalid VigilAgent backend URL: ${backendUrl}`);
    }

    if (parsed.protocol === 'http:' && !isLocalhostUrl(backendUrl)) {
        throw new Error('VigilAgent refuses to send API keys over plain HTTP. Use an https:// backend URL for remote servers (http://localhost is allowed for local development).');
    }
}
