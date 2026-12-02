// Extension Development Host (EDH) smoke test. This file is loaded by the
// VS Code test runner (--extensionTestsPath), NOT by vitest: it imports the
// real `vscode` module, which only exists inside an extension host.

import * as assert from 'assert';
import * as vscode from 'vscode';

const EXTENSION_ID = 'vigilagent.vigilagent';
const REQUIRED_COMMANDS = ['vigilagent.dualEngine', 'vigilagent.scanFile'];

function withTimeout<T>(thenable: Thenable<T>, ms: number, label: string): Promise<T> {
    return Promise.race([
        Promise.resolve(thenable),
        new Promise<T>((_, reject) => setTimeout(
            () => reject(new Error(`[e2e] timeout after ${ms}ms: ${label}`)), ms
        )),
    ]);
}

export async function run(): Promise<void> {
    const checks: string[] = [];
    try {
        // An untitled document is the lightest possible editor surface.
        const doc = await withTimeout(
            vscode.workspace.openTextDocument({ content: 'const x = 1;', language: 'typescript' }),
            10000, 'openTextDocument'
        );
        await withTimeout(vscode.window.showTextDocument(doc), 10000, 'showTextDocument');
        checks.push('opened untitled TypeScript document');

        // Refresh/Findings commands have onCommand activation events, so
        // executing one is a deterministic way to trigger activation.
        await withTimeout(
            vscode.commands.executeCommand('vigilagent.refreshFindings'),
            15000, 'executeCommand(vigilagent.refreshFindings)'
        );

        const extension = vscode.extensions.getExtension(EXTENSION_ID);
        assert.ok(extension, `extension ${EXTENSION_ID} not found in EDH`);
        await withTimeout(extension.activate(), 15000, 'extension.activate');
        assert.strictEqual(extension.isActive, true, 'extension did not activate');
        checks.push(`extension ${EXTENSION_ID} active`);

        const commands = await withTimeout(vscode.commands.getCommands(true), 10000, 'getCommands');
        for (const id of REQUIRED_COMMANDS) {
            assert.ok(commands.includes(id), `command ${id} not registered`);
        }
        checks.push(`commands registered: ${REQUIRED_COMMANDS.join(', ')}`);

        // Language model provider registration: assert what this VS Code build
        // actually exposes. selectChatModels may return [] when the gateway is
        // offline, so only the API shape/callability is asserted here.
        const lm = (vscode as unknown as {
            lm?: {
                registerLanguageModelChatProvider?: unknown;
                selectChatModels?: (query: { vendor: string }) => Promise<readonly unknown[]>;
            };
        }).lm;

        if (lm) {
            assert.strictEqual(
                typeof lm.registerLanguageModelChatProvider, 'function',
                'vscode.lm exists but registerLanguageModelChatProvider is missing'
            );
            checks.push('vscode.lm.registerLanguageModelChatProvider exposed');
            if (typeof lm.selectChatModels === 'function') {
                const models = await withTimeout(
                    lm.selectChatModels({ vendor: 'vigilagent' }), 10000, 'lm.selectChatModels'
                );
                assert.ok(Array.isArray(models), 'lm.selectChatModels did not return an array');
                checks.push(`lm.selectChatModels(vigilagent) ok (${models.length} model(s))`);
            }
        } else {
            checks.push('vscode.lm not exposed by this VS Code build — provider API check skipped');
        }

        console.log(`[e2e] PASS — ${checks.join('; ')}`);
    } catch (err) {
        console.error('[e2e] FAIL —', err);
        throw err;
    }
}
