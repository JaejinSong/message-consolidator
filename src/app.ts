import '../static/style.css';
import { state, updateLang, updateTheme, updateMessages } from './state';
import { renderUILanguage } from './renderers/i18n-renderer';
import {
    renderMessages,
    updateUserProfile,
    initMessageGridEvents,
    setTheme,
    bindGetQRBtn,
    bindWhatsAppStatus,
    bindGmailStatus,
    bindTelegramStatus,
    bindGlobalClicks,
    bindThemeToggle,
} from './renderer';
import { bindTelegramModal } from './renderers/telegram-modal-renderer';
import { setupConnectionsTab, rerenderConnections, handleSlackAuthRedirect } from './renderers/connections-renderer';
import { renderAdminPanel } from './renderers/admin-renderer';
import { initTaskAddPanel } from './renderers/task-add-renderer';
import { initLearningTab } from './renderers/learning-renderer';
import { initCommitmentsToggle, loadCommitmentsTab, reloadCommitmentsIfActive } from './renderers/commitments-renderer';
import { initNavigation, openConnectionsSettings } from './renderers/navigation';
import { initMergeControls } from './renderers/merge-tasks';
import { linkWithQR, stopQRAutoRefresh } from './renderers/whatsapp-qr-flow';
import { fetchMessages, invalidatePendingFetches } from './services/messageSync';
import { checkAllStatus } from './services/statusService';
import { taskHandlers } from './services/taskActions';
import { createConnectionHandlers } from './services/connectionActions';
import { ServiceHandlers, UserProfile } from './types';
import { archive } from './archive';
import { modals } from './modals';
import { insights } from './insights';
import { guide } from './guide';
import { events, EVENTS } from './events';
import { safeAsync, hasSessionHint, setupTabs, tabIdFromHash } from './utils';
import { POLLING_INTERVALS } from './constants';
import { api } from './api';

let isFetchingUserProfile = false;
const activeTimers: ReturnType<typeof setTimeout>[] = [];

const handlers: ServiceHandlers = {
    ...taskHandlers,
    ...createConnectionHandlers(checkAllStatus),
};

const fetchUserProfile = safeAsync(async () => {
    if (isFetchingUserProfile) return;
    isFetchingUserProfile = true;
    try {
        const data = await api.fetchUserProfile();
        state.userProfile = data;
        events.emit(EVENTS.USER_PROFILE_UPDATED, state.userProfile);
    } finally {
        isFetchingUserProfile = false;
    }
    // Call fetchMessages AFTER releasing the lock to avoid blocking
    await fetchMessages(true);
}, { triggerAuthOverlay: true });

// --- Event Subscriptions ---

events.on(EVENTS.TASK_COMPLETED, () => {
    void fetchUserProfile().catch(error => console.error('[Profile] refresh failed', error));
});

events.on(EVENTS.USER_PROFILE_UPDATED, (profile: UserProfile) => {
    updateUserProfile(profile);
});

events.on(EVENTS.LANGUAGE_CHANGED, () => {
    rerenderConnections();
});

const initTheme = () => {
    setTheme(state.currentTheme || 'dark');
    bindThemeToggle((isLight: boolean) => {
        const newTheme = isLight ? 'light' : 'dark';
        updateTheme(newTheme);
        setTheme(newTheme);
        events.emit(EVENTS.THEME_CHANGED, newTheme);
    });
};

const initLanguageSelector = () => {
    const langSelect = document.getElementById('languageSelect') as HTMLSelectElement;
    if (langSelect) {
        langSelect.value = state.currentLang;
        langSelect.addEventListener('change', async (e: Event) => {
            const target = e.target as HTMLSelectElement;
            const lang = target.value;
            updateLang(lang);
            invalidatePendingFetches();
            updateMessages({ inbox: [], delegated: [], reference: [] });
            renderMessages(state.messages);
            events.emit(EVENTS.LANGUAGE_CHANGED, lang);
            renderUILanguage(lang);
            try {
                await fetchMessages(true);
                if (archive.isVisible()) {
                    archive.fetch();
                }
                reloadCommitmentsIfActive();
            } catch (e) {
                console.error('[I18n] Language switch refresh failed', e);
            }
        });
    }
};

const initActionButtons = () => {
    bindGetQRBtn(() => linkWithQR(checkAllStatus));

    // Why: per-channel sub-modals open from the connection cards, not from the header icons.
    bindWhatsAppStatus(openConnectionsSettings);
    bindGmailStatus(openConnectionsSettings);
    bindTelegramStatus(openConnectionsSettings);

    bindTelegramModal({
        onConnected: () => checkAllStatus(true),
        onLoggedOut: () => checkAllStatus(true)
    });

    // New Bindings for logout/disconnect/relink
    document.getElementById('waLogoutBtn')?.addEventListener('click', handlers.onWhatsAppLogout);
    document.getElementById('waRelinkBtn')?.addEventListener('click', handlers.onWhatsAppRelink);
    document.getElementById('gmailDisconnectBtn')?.addEventListener('click', handlers.onGmailDisconnect);
    document.getElementById('gmailConnectBtn')?.addEventListener('click', handlers.onGmailConnect);
    document.getElementById('closeGmailModalBtn')?.addEventListener('click', () => {
        const modal = document.getElementById('gmailModal');
        if (modal) {
            modal.classList.add('hidden');
            modal.style.display = 'none';
        }
    });
    document.getElementById('closeWaModalBtn')?.addEventListener('click', () => {
        const modal = document.getElementById('waModal');
        if (modal) {
            modal.classList.add('hidden');
            modal.style.display = 'none';
        }
        stopQRAutoRefresh();
    });

    bindGlobalClicks({});

    initMergeControls(() => fetchMessages(true));
};

const schedulePoll = (task: (bypass: boolean) => Promise<void>, interval: number) => {
    const timer = setTimeout(async () => {
        try {
            await task(false);
        } catch (error) {
            console.error('[Polling] refresh failed', error);
        } finally {
            const idx = activeTimers.indexOf(timer);
            if (idx !== -1) activeTimers.splice(idx, 1);
            schedulePoll(task, interval);
        }
    }, interval);
    activeTimers.push(timer);
};

const initVisibilityListener = () => {
    document.addEventListener('visibilitychange', () => {
        if (!document.hidden) {
            console.log('[I18n] Tab active! Refreshing data and status');
            // Explicitly sync when coming back to the tab
            fetchMessages(true);
            checkAllStatus(true);
        }
    });
};

const initPolling = () => {
    activeTimers.forEach(clearTimeout);
    activeTimers.length = 0;

    // Consolidated polling for messages and statuses
    schedulePoll(fetchMessages, POLLING_INTERVALS.MESSAGES);
    schedulePoll(checkAllStatus, POLLING_INTERVALS.WHATSAPP); 
};

const initApp = () => {
    console.log("Initializing Modular App...");

    if (!hasSessionHint()) {
        console.warn("No session hint found. Triggering login overlay.");
        const overlay = document.getElementById('loginOverlay');
        if (overlay) {
            overlay.classList.remove('hidden');
            overlay.style.display = 'flex';
        }
        // Do not proceed with initialization if no session hint
        return;
    }

    // Explicitly hide overlay if session hint is present
    const overlay = document.getElementById('loginOverlay');
    if (overlay) {
        overlay.classList.add('hidden');
        overlay.style.display = 'none';
    }

    renderUILanguage(state.currentLang);
    handleSlackAuthRedirect();
    initTheme();
    initLanguageSelector();

    setupTabs('#dashboardContent .tab-btn', '#dashboardContent .c-tabs__panel', 'data-tab', 'active', async (tabId?: string) => {
        if (tabId === 'commitmentsTab') {
            await loadCommitmentsTab('mine');
        } else if (tabId === 'learningTab') {
            await initLearningTab();
        } else {
            await fetchMessages(true);
        }
    });

    const hashTab = tabIdFromHash(location.hash, ['learningTab'] as const);
    if (hashTab) {
        document.querySelector<HTMLButtonElement>(`#dashboardContent .tab-btn[data-tab="${hashTab}"]`)?.click();
    }

    document.getElementById('deadlineFilterBar')?.addEventListener('click', (e) => {
        const btn = (e.target as HTMLElement).closest<HTMLButtonElement>('[data-dl-filter]');
        if (!btn) return;
        const filter = btn.dataset.dlFilter as typeof state.deadlineFilter;
        state.deadlineFilter = filter;
        document.querySelectorAll('#deadlineFilterBar [data-dl-filter]').forEach(b => b.classList.remove('c-deadline-filter__btn--active'));
        btn.classList.add('c-deadline-filter__btn--active');
        renderMessages(state.messages);
    });

    let taskSearchDebounce: ReturnType<typeof setTimeout> | undefined;
    document.getElementById('taskSearch')?.addEventListener('input', (e) => {
        clearTimeout(taskSearchDebounce);
        invalidatePendingFetches();
        state.taskSearchQuery = (e.target as HTMLInputElement).value;
        state.isTaskSearchResult = [...state.taskSearchQuery.trim()].length >= 3;
        updateMessages({ inbox: [], delegated: [], reference: [] });
        renderMessages(state.messages);
        taskSearchDebounce = setTimeout(() => {
            void fetchMessages(true).catch(error => console.error('[Search] refresh failed', error));
        }, 300);
    });
    setupTabs('.c-settings__tab', '.c-settings__panel', 'data-settings-tab', 'c-settings__tab--active', (tabId: string) => {
        if (tabId === 'tokenUsageTab') {
            modals.fetchTokenUsage();
        } else if (tabId === 'connectionsTab') {
            setupConnectionsTab();
        } else if (tabId === 'adminTab') {
            void renderAdminPanel();
        }
    });
    // Why: a tab opened from the URL hash must not be replaced by the default tab.
    if (!hashTab) {
        setTimeout(() => (document.querySelector('[data-tab="receivedTasksTab"]') as HTMLElement)?.click(), 500);
    }

    initCommitmentsToggle();

    initNavigation(() => fetchMessages(true));
    initActionButtons();
    
    // Initialize Event Delegation for all grids
    ['receivedTasksList', 'delegatedTasksList', 'referenceTasksList', 'allTasksList'].forEach(id => {
        initMessageGridEvents(id, handlers);
    });

    archive.init(fetchMessages);
    modals.init(fetchMessages);
    initTaskAddPanel(() => fetchMessages(true));
    insights.init?.();
    guide.init();
    setupConnectionsTab();

    void fetchUserProfile().catch(error => console.error('[Profile] refresh failed', error));
    checkAllStatus(true);

    initPolling();
    initVisibilityListener();
};

document.addEventListener('DOMContentLoaded', initApp);
