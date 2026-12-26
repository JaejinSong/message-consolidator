import { describe, it, expect } from 'vitest';
import { state, applyTaskCompletion } from './state';
import type { Message } from './types';

describe('completion state reconciliation', () => {
    it('keeps translations while applying authoritative completion fields', () => {
        const local = { id: 1, task: 'translated', task_ko: 'translated', done: false, is_translating: true, subtasks: [{ task: 'translated subtask', done: false }] } as Message;
        state.messages = { inbox: [local], delegated: [], reference: [] };
        const container = state.messages;
        applyTaskCompletion(1, { ...local, task: 'server', done: true, completed_at: 'server-time', metadata: { updated: true }, subtasks: [{ task: 'server subtask', done: true }] });
        expect(state.messages).toBe(container);
        expect(state.messages.inbox[0]).toMatchObject({ task: 'translated', task_ko: 'translated', is_translating: true, done: true, completed_at: 'server-time', metadata: { updated: true }, subtasks: [{ task: 'translated subtask', done: true }] });
    });
});
