// @vitest-environment happy-dom
import { beforeAll, describe, expect, it, vi } from 'vitest';
import { api } from './api';
import { state } from './state';
import type { CommitmentsResponse } from './types';

vi.mock('./api', () => ({ api: {
    fetchCommitments: vi.fn(),
    fetchMessages: vi.fn().mockResolvedValue({ inbox: [], delegated: [], reference: [] }),
    fetchUserProfile: vi.fn().mockResolvedValue({ email: '', picture: '', name: '' }),
    fetchSlackStatus: vi.fn().mockResolvedValue({ status: 'disconnected' }),
    fetchWhatsAppStatus: vi.fn().mockResolvedValue({ status: 'disconnected' }),
    fetchTelegramStatus: vi.fn().mockResolvedValue({ status: 'disconnected' }),
    fetchLINEStatus: vi.fn().mockResolvedValue({ status: 'disconnected' }),
} }));
vi.mock('./archive', () => ({ archive: { init: vi.fn(), isVisible: () => false } }));
vi.mock('./modals', () => ({ modals: { init: vi.fn() } }));
vi.mock('./insights', () => ({ insights: { init: vi.fn() } }));
vi.mock('./guide', () => ({ guide: { init: vi.fn() } }));
vi.mock('./services/authService', () => ({ authService: { checkGmailStatus: vi.fn().mockResolvedValue({ connected: false }) } }));
vi.mock('./renderers/connections-renderer', () => ({ setupConnectionsTab: vi.fn(), renderConnections: vi.fn(), rerenderConnections: vi.fn(), handleSlackAuthRedirect: vi.fn() }));
vi.mock('./renderers/telegram-modal-renderer', () => ({ bindTelegramModal: vi.fn() }));
vi.mock('./renderers/task-add-renderer', () => ({ initTaskAddPanel: vi.fn() }));
vi.mock('./renderers/i18n-renderer', () => ({ renderUILanguage: vi.fn() }));

const IMG = '<img src=x onerror=alert(1)>';
const item = { id: 1, task: IMG, requester: IMG, assignee: IMG, category: 'promise', room: IMG, source: IMG,
    deadline_date: '"><img src=x>', deadline_inferred: true, days_open: 3 };
const stalled = { id: 2, task: IMG, requester: IMG, assignee: IMG, room: 'r', source: 'slack', days_stalled: 31 };
const response: CommitmentsResponse = {
    overdue: [item], undated: [item], active: [item],
    stalled: { mine: [stalled], observed: [stalled] },
};
const LISTS = ['commitmentsOverdueList', 'commitmentsUndatedList', 'commitmentsActiveList', 'stalledMineList', 'stalledObservedList'];

describe('commitments tab', () => {
    beforeAll(async () => {
        await import('./app');
        document.cookie = 'session_active=true; path=/';
        document.body.innerHTML = `<button id="cmtViewMine"></button><button id="cmtViewWaiting"></button>
            ${LISTS.map(id => `<div id="${id}"></div>`).join('')}`;
        state.currentLang = 'en';
        vi.mocked(api.fetchCommitments).mockResolvedValue(response);
        document.dispatchEvent(new Event('DOMContentLoaded'));
        document.getElementById('cmtViewMine')!.click();
        await vi.waitFor(() => expect(document.querySelector('#stalledObservedList .c-task-card')).not.toBeNull());
    });

    it.each(LISTS)('renders sender-controlled text in %s as inert text', listId => {
        const list = document.getElementById(listId)!;
        expect(list.querySelector('img')).toBeNull();
        expect(list.querySelector('.c-task-card__task')?.textContent).toBe(IMG);
    });
});
