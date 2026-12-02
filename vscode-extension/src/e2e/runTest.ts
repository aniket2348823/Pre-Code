// Entry point for `npm run test:e2e`. Compiled by `tsc -p ./` to
// dist/e2e/runTest.js and launched with plain node (no ts-node needed).

import * as fs from 'fs';
import * as path from 'path';
import { runTests } from '@vscode/test-electron';

const TIMEOUT_MS = 120_000;
const INSTALLED_CODE = 'D:/Microsoft VS Code/Code.exe';

async function main(): Promise<void> {
    const extensionDevelopmentPath = path.resolve(__dirname, '../..');
    const extensionTestsPath = path.resolve(__dirname, './activation.test');
    // Prefer the installed VS Code so no test-binary download is required.
    // Override with VSCODE_EXECUTABLE_PATH, or fall back to @vscode/test-electron
    // downloading stable if neither exists.
    const vscodeExecutablePath = process.env.VSCODE_EXECUTABLE_PATH
        || (fs.existsSync(INSTALLED_CODE) ? INSTALLED_CODE : undefined);

    const timer = setTimeout(() => {
        console.error(`[e2e] HARD TIMEOUT after ${TIMEOUT_MS}ms — terminating EDH run`);
        process.exit(124);
    }, TIMEOUT_MS);

    try {
        console.log(`[e2e] launching EDH from ${extensionDevelopmentPath}`);
        console.log(`[e2e] vscodeExecutablePath=${vscodeExecutablePath ?? '(download stable)'}`);
        const exitCode = await runTests({
            ...(vscodeExecutablePath ? { vscodeExecutablePath } : { version: 'stable' as const }),
            extensionDevelopmentPath,
            extensionTestsPath,
            launchArgs: ['--disable-extensions', '--disable-workspace-trust'],
        });
        console.log(`[e2e] runTests exit code: ${exitCode}`);
    } catch (err) {
        console.error('[e2e] EDH run failed:', err);
        process.exitCode = 1;
    } finally {
        clearTimeout(timer);
    }
}

void main();
