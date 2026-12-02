import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';

// Real-stream tests for VigilAgentClient.chatViaGateway. The transport is a
// mocked fetch whose body is a genuine ReadableStream emitting realistic SSE
// bytes — including lines split across chunk boundaries — so the parser is
// exercised the way the extension host exercises it.

vi.mock('vscode', () => ({
    workspace: {
        getConfiguration: () => ({ get: (_key: string, fallback?: unknown) => fallback }),
    },
}));

const GATEWAY = 'http://localhost:9090';
const MESSAGES = [{ role: 'user', content: 'review this code' }];

interface FetchCall {
    url: string;
    init: RequestInit;
}

let fetchMock: ReturnType<typeof vi.fn>;
let calls: FetchCall[];

function sseResponse(
    chunks: Array<string | Uint8Array>,
    headers: Record<string, string> = {},
    status = 200,
    errorBody = ''
): Response {
    const encoder = new TextEncoder();
    const bytes = chunks.map((c) => (typeof c === 'string' ? encoder.encode(c) : c));
    return {
        ok: status >= 200 && status < 300,
        status,
        headers: new Headers(headers),
        body: new ReadableStream<Uint8Array>({
            start(controller) {
                for (const b of bytes) { controller.enqueue(b); }
                controller.close();
            },
        }),
        text: async () => errorBody || bytes.map((b) => new TextDecoder().decode(b)).join(''),
    } as unknown as Response;
}

function streamResponse(stream: ReadableStream<Uint8Array>, headers: Record<string, string> = {}): Response {
    return {
        ok: true,
        status: 200,
        headers: new Headers(headers),
        body: stream,
        text: async () => '',
    } as unknown as Response;
}

async function newClient() {
    const { VigilAgentClient } = await import('./client.js');
    const client = new VigilAgentClient(GATEWAY);
    client.setContext({
        secrets: {
            get: async (key: string) => (key === 'vigilagent.apiKey' ? 'va_test-key' : undefined),
        },
    } as any);
    return client;
}

beforeEach(() => {
    calls = [];
    fetchMock = vi.fn(async (_url: string, _init: RequestInit) => {
        throw new Error('fetchMock: no response configured');
    });
    vi.stubGlobal('fetch', fetchMock);
});

afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
});

function setResponse(response: Response): void {
    fetchMock.mockImplementation(async (url: string, init: RequestInit) => {
        calls.push({ url, init });
        return response;
    });
}

describe('chatViaGateway SSE stream parsing', () => {
    it('fires incremental deltas, prefers authoritative completed text, and extracts headers', async () => {
        const deltas: string[] = [];
        setResponse(sseResponse([
            // First SSE line is split inside the JSON payload across chunks.
            'data: {"type":"response.output_text.delta","delta":"Hel',
            'lo"}\n\n' +
            'data: {"type":"response.output_text.delta","delta":" world"}\n\n' +
            ': keepalive\n\n\n' +
            'data: {"type":"response.completed","response":{"output":[{"content":[{"text":"Authoritative final text."}]}]},' +
            '"vigilagent":{"verdict":"pass","grade":"A","score":97,"findings_count":0}}\n\n' +
            'data: [DONE]\n\n',
        ], {
            'X-VigilAgent-Scan-ID': 'scan-42',
            'X-VigilAgent-Provenance': 'verified',
            'X-VigilAgent-Design-Gate': 'passed',
        }));

        const result = await (await newClient()).chatViaGateway(GATEWAY, MESSAGES, 'vigil-model', (d) => deltas.push(d));

        // The split line is buffered until its newline, so it yields one delta.
        expect(deltas).toEqual(['Hello', ' world']);
        expect(deltas.join('')).toBe('Hello world');
        expect(result.text).toBe('Authoritative final text.');
        expect(result.model).toBe('vigil-model');
        expect(result.scanId).toBe('scan-42');
        expect(result.provenance).toBe('verified');
        expect(result.designGate).toBe('passed');
        expect(result.vigilagent).toEqual({ verdict: 'pass', grade: 'A', score: 97, findings_count: 0 });
        expect(calls).toHaveLength(1);
        expect(calls[0].url).toBe(`${GATEWAY}/v1/responses`);
        expect(calls[0].init.headers).toMatchObject({
            'X-API-Key': 'va_test-key',
            'X-VigilAgent-Mode': 'balanced',
        });
        expect(JSON.parse(String(calls[0].init.body))).toEqual({
            model: 'vigil-model', stream: true, input: MESSAGES,
        });
    });

    it('preserves a multibyte delta when a UTF-8 character is split across chunks', async () => {
        const deltas: string[] = [];
        const full = 'data: {"type":"response.output_text.delta","delta":"a€b"}\n\ndata: [DONE]\n\n';
        const bytes = Buffer.from(full, 'utf8');
        const split = bytes.indexOf(0xE2) + 1; // inside the 3-byte euro sign
        expect(split).toBeGreaterThan(0);

        setResponse(sseResponse([
            Uint8Array.from(bytes.subarray(0, split)),
            Uint8Array.from(bytes.subarray(split)),
        ]));

        const result = await (await newClient()).chatViaGateway(GATEWAY, MESSAGES, 'm', (d) => deltas.push(d));

        expect(deltas).toEqual(['a€b']);
        expect(result.text).toBe('a€b');
    });

    it('uses header verdict/grade when completed carries no vigilagent object and tolerates a final line without newline', async () => {
        setResponse(sseResponse([
            'data: {"type":"response.output_text.delta","delta":"draft"}\n\n' +
            'data: {"type":"response.completed","response":{"output":[{"content":[{"text":"final"}]}]}}\n\n' +
            'data: [DONE]', // no trailing newline: must be handled from the residual buffer
        ], {
            'X-VigilAgent-Verdict': 'warn',
            'X-VigilAgent-Grade': 'B',
            'X-VigilAgent-Score': '74',
            'X-VigilAgent-Findings': '2',
        }));

        const result = await (await newClient()).chatViaGateway(GATEWAY, MESSAGES, 'm');

        expect(result.text).toBe('final');
        expect(result.vigilagent).toEqual({ verdict: 'warn', grade: 'B', score: 74, findings_count: 2 });
    });

    it('throws with the gateway failure message on response.failed', async () => {
        setResponse(sseResponse([
            'data: {"type":"response.output_text.delta","delta":"partial"}\n\n' +
            'data: {"type":"response.failed","response":{"error":{"message":"held review"}}}\n\n',
        ]));

        await expect((await newClient()).chatViaGateway(GATEWAY, MESSAGES, 'm'))
            .rejects.toThrow(/blocked the response: held review/);
    });

    it('throws the default policy message when response.failed has no error detail', async () => {
        setResponse(sseResponse(['data: {"type":"response.failed","response":{}}\n\n']));

        await expect((await newClient()).chatViaGateway(GATEWAY, MESSAGES, 'm'))
            .rejects.toThrow(/blocked by VigilAgent policy/);
    });

    it('throws on a non-OK gateway response before reading the body', async () => {
        setResponse(sseResponse([], { 'X-VigilAgent-Scan-ID': 'scan-err' }, 451, '{"error":"policy_block"}'));

        await expect((await newClient()).chatViaGateway(GATEWAY, MESSAGES, 'm'))
            .rejects.toThrow(/Gateway error \(451\): \{"error":"policy_block"\}/);
    });

    it('ignores malformed, non-data, and unknown-event SSE lines', async () => {
        setResponse(sseResponse([
            'not-data: {"type":"response.output_text.delta","delta":"ignored"}\n\n' +
            'data: {not json}\n\n' +
            'data: {"type":"something.else","delta":"ignored"}\n\n' +
            'data: {"type":"response.output_text.delta","delta":"tail"}',
        ]));

        const result = await (await newClient()).chatViaGateway(GATEWAY, MESSAGES, 'm');

        expect(result.text).toBe('tail');
    });

    it('aborts the in-flight request when the caller passes an AbortSignal', async () => {
        const client = await newClient();
        const controller = new AbortController();
        const deltas: string[] = [];
        let observedSignal: AbortSignal | undefined;

        fetchMock.mockImplementation(async (url: string, init: RequestInit) => {
            calls.push({ url, init });
            const signal = init.signal as AbortSignal;
            observedSignal = signal;
            expect(signal).toBeInstanceOf(AbortSignal);
            const body = new ReadableStream<Uint8Array>({
                start(bridge) {
                    signal.addEventListener('abort', () => {
                        bridge.error(signal.reason ?? new DOMException('Aborted', 'AbortError'));
                    });
                    bridge.enqueue(new TextEncoder().encode(
                        'data: {"type":"response.output_text.delta","delta":"partial"}\n\n'
                    ));
                },
            });
            return streamResponse(body);
        });

        const pending = client.chatViaGateway(GATEWAY, MESSAGES, 'm', (d) => deltas.push(d), controller.signal);
        await vi.waitFor(() => expect(deltas).toEqual(['partial']));
        controller.abort();

        await expect(pending).rejects.toThrow(/aborted/i);
        expect(observedSignal?.aborted).toBe(true);
    }, 3000);
});
