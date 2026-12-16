import { test } from 'node:test';
import assert from 'node:assert/strict';
import { useChannelViewStore } from './store';

// 默认本来就是名称升序时也要完成三态循环, 第三下必须消除表头箭头。
test('名称表头不会被相同的默认排序卡住', () => {
    const initial = useChannelViewStore.getState();
    try {
        initial.setSort({ key: 'name', desc: false });
        initial.toggleColumn('name');
        assert.deepEqual(useChannelViewStore.getState().headerSort, { key: 'name', desc: false });
        initial.toggleColumn('name');
        assert.deepEqual(useChannelViewStore.getState().sort, { key: 'name', desc: true });
        initial.toggleColumn('name');
        assert.equal(useChannelViewStore.getState().headerSort, null);
        assert.deepEqual(useChannelViewStore.getState().sort, { key: 'name', desc: false });
    } finally {
        useChannelViewStore.setState(initial);
    }
});

test('数值列第三下恢复手动顺序, 换列重新开始而不改默认顺序', () => {
    const initial = useChannelViewStore.getState();
    try {
        initial.setSort('manual');
        initial.toggleColumn('requestCount');
        assert.deepEqual(useChannelViewStore.getState().sort, { key: 'requestCount', desc: true });
        initial.toggleColumn('name');
        assert.deepEqual(useChannelViewStore.getState().sort, { key: 'name', desc: false });
        assert.equal(useChannelViewStore.getState().base, 'manual');
        initial.toggleColumn('requestCount');
        initial.toggleColumn('requestCount');
        assert.deepEqual(useChannelViewStore.getState().sort, { key: 'requestCount', desc: false });
        initial.toggleColumn('requestCount');
        assert.equal(useChannelViewStore.getState().sort, 'manual');
        assert.equal(useChannelViewStore.getState().headerSort, null);
    } finally {
        useChannelViewStore.setState(initial);
    }
});
