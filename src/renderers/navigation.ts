import { archive } from '../archive';
import { insights } from '../insights';
import { guide } from '../guide';
import { setupConnectionsTab } from './connections-renderer';

// Why: header channel icons funnel into Settings → Connections instead of per-channel modals.
export function openConnectionsSettings(): void {
    const modal = document.getElementById('settingsModal');
    if (!modal) return;
    modal.classList.remove('hidden');
    (modal as HTMLElement).style.display = 'flex';
    (document.querySelector('[data-settings-tab="connectionsTab"]') as HTMLElement | null)?.click();
    setupConnectionsTab();
}

export const initNavigation = (onShowDashboard: () => void) => {
    const showView = (view: string) => {
        console.log(`[Navigation] Switching to: ${view}`);
        window.scrollTo(0, 0);
        const dashboardContent = document.getElementById('dashboardContent');
        const dashboardHeader = document.querySelector('.dashboard-header');
        const archiveSection = document.getElementById('archiveSection');
        const insightsSection = document.getElementById('insightsSection');
        const guideSection = document.getElementById('guideSection');
        const navTabs = document.querySelectorAll('.c-main-nav__item');

        [dashboardContent, dashboardHeader, archiveSection, insightsSection, guideSection].forEach(el => {
            el?.classList.add('hidden');
        });

        if (view === 'archive') {
            archiveSection?.classList.remove('hidden');
            archive.onShow();
        } else if (view === 'insights') {
            insightsSection?.classList.remove('hidden');
            // Allow browser to perform layout before initializing charts
            requestAnimationFrame(() => {
                insights.onShow();
            });
        } else if (view === 'guide') {
            guideSection?.classList.remove('hidden');
            guide.onShow();
        } else {
            dashboardContent?.classList.remove('hidden');
            dashboardHeader?.classList.remove('hidden');
            onShowDashboard();
        }

        navTabs.forEach(tab => {
            const isMatch = tab.getAttribute('data-view') === view;
            tab.classList.toggle('c-main-nav__item--active', isMatch);
        });
    };

    // Event Delegation for Main Navigation
    const navContainer = document.querySelector('.c-main-nav');
    if (navContainer) {
        navContainer.addEventListener('click', (e) => {
            const target = (e.target as HTMLElement).closest('.c-main-nav__item') as HTMLElement;
            if (!target) return;
            
            const view = target.getAttribute('data-view');
            if (view) showView(view);
        });
    }

    const closeArchive = () => showView('dashboard');
    document.getElementById('closeArchiveBtn')?.addEventListener('click', closeArchive);
    document.getElementById('backToDashBtn')?.addEventListener('click', closeArchive);
};
