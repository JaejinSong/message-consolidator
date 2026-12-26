// @vitest-environment happy-dom
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';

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
vi.mock('./renderers/learning-renderer', () => ({ initLearningTab: vi.fn() }));
vi.mock('./renderers/i18n-renderer', () => ({ renderUILanguage: vi.fn() }));

const activeTab = () => document.querySelector('.tab-btn.active')?.getAttribute('data-tab');

function boot(hash: string): void {
    location.hash = hash;
    document.dispatchEvent(new Event('DOMContentLoaded'));
}

describe('initial dashboard tab', () => {
    beforeAll(async () => {
        await import('./app');
        document.cookie = 'session_active=true; path=/';
    });

    beforeEach(() => {
        vi.useFakeTimers();
        document.body.innerHTML = `<div id="dashboardContent">
            <button class="tab-btn" data-tab="receivedTasksTab"></button>
            <button class="tab-btn" data-tab="learningTab"></button>
            <div id="receivedTasksTab" class="c-tabs__panel"></div>
            <div id="learningTab" class="c-tabs__panel"></div></div>`;
    });

    afterEach(() => {
        vi.useRealTimers();
    });

    it('stays on the learning tab opened from the digest link', async () => {
        boot('#learningTab');
        expect(activeTab()).toBe('learningTab');
        await vi.advanceTimersByTimeAsync(1000);
        expect(activeTab()).toBe('learningTab');
    });

    it.each(['', '#unknownTab'])('opens the received tab for hash %j', async hash => {
        boot(hash);
        await vi.advanceTimersByTimeAsync(1000);
        expect(activeTab()).toBe('receivedTasksTab');
    });
});
