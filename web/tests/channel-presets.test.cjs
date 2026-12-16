// node --test tests/channel-presets.test.cjs
// 执行真实预设模块；仅替换与 URL 无关的图标导入，不发送上游请求。
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { test } = require('node:test');
const ts = require('typescript');
const source = fs.readFileSync(path.join(__dirname, '../src/lib/channel-presets.tsx'), 'utf8');
const { outputText } = ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
});
const context = { exports: {}, require: (name) => {
    assert.match(name, /^@thesvg\/react\//);
    return { default: () => null };
} };
vm.runInNewContext(outputText, context);
const { CHANNEL_PRESETS } = context.exports;
const presets = new Map(CHANNEL_PRESETS.map((p) => [p.id, p]));

test('所有预设 ID 唯一且接口路径为绝对路径', () => {
    assert.equal(presets.size, CHANNEL_PRESETS.length);
    for (const p of CHANNEL_PRESETS) {
        for (const field of ['openai_chat_completion_path', 'openai_response_path', 'anthropic_message_path']) {
            assert.ok(p[field].startsWith('/'), `${p.id}: ${field}`);
        }
    }
});
