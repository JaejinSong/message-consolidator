import { api } from '../api';
import { state } from '../state';
import { I18N_DATA } from '../locales';
import { sortCommitments, formatDeadlineDisplay } from '../logic/commitments';
import { escapeHTML } from '../utils';
import { CommitmentItem, CommitmentsResponse, StalledItem } from '../types';
import { showToast } from './ui-effects';

export function initCommitmentsToggle(): void {
    document.getElementById('cmtViewMine')?.addEventListener('click', () => {
        document.getElementById('cmtViewMine')?.classList.add('active');
        document.getElementById('cmtViewWaiting')?.classList.remove('active');
        void loadCommitmentsTab('mine');
    });
    document.getElementById('cmtViewWaiting')?.addEventListener('click', () => {
        document.getElementById('cmtViewWaiting')?.classList.add('active');
        document.getElementById('cmtViewMine')?.classList.remove('active');
        void loadCommitmentsTab('waiting');
    });
}

// Why: Remember the active commitment view so a language switch can re-fetch it.
let currentCommitmentView: 'mine' | 'waiting' = 'mine';

export async function loadCommitmentsTab(view: 'mine' | 'waiting'): Promise<void> {
    currentCommitmentView = view;
    try {
        const resp = await api.fetchCommitments(view, state.currentLang || 'en');
        renderCommitmentsView(resp);
    } catch {
        showToast('Failed to load commitments', 'error');
    }
}

// Why: task text is translated server-side per request, so a language switch must re-fetch.
export function reloadCommitmentsIfActive(): void {
    if (document.getElementById('commitmentsTab')?.classList.contains('active')) {
        void loadCommitmentsTab(currentCommitmentView);
    }
}

function renderCommitmentsView(resp: CommitmentsResponse): void {
    const sorted = sortCommitments(resp);
    const stalledTotal = (resp.stalled?.mine?.length ?? 0) + (resp.stalled?.observed?.length ?? 0);
    const total = sorted.overdue.length + sorted.undated.length + sorted.active.length + stalledTotal;

    const emptyEl = document.getElementById('commitmentsEmpty');
    if (emptyEl) emptyEl.classList.toggle('hidden', total > 0);

    const renderList = (listId: string, sectionId: string, items: CommitmentItem[]) => {
        const section = document.getElementById(sectionId);
        if (section) section.classList.toggle('hidden', items.length === 0);
        const el = document.getElementById(listId);
        if (!el) return;
        el.innerHTML = items.map(item => {
            const dl = formatDeadlineDisplay(item);
            const dlAttr = item.deadline_inferred ? ` title="${escapeHTML(I18N_DATA[state.currentLang]?.deadlineInferred ?? 'AI-inferred date')}"` : '';
            return `<div class="c-task-card c-task-card--commitment">
                <span class="c-task-card__task">${escapeHTML(item.task)}</span>
                ${dl ? `<span class="c-task-card__deadline"${dlAttr}>${escapeHTML(dl)}</span>` : ''}
                <span class="c-task-card__meta">${escapeHTML(item.source)}/${escapeHTML(item.room)}</span>
                <span class="c-task-card__days">D+${Number(item.days_open)}</span>
            </div>`;
        }).join('');
    };

    renderList('commitmentsOverdueList', 'commitmentsOverdue', sorted.overdue);
    renderList('commitmentsUndatedList', 'commitmentsUndated', sorted.undated);
    renderList('commitmentsActiveList', 'commitmentsActive', sorted.active);

    const stalled = resp.stalled;
    const stalledSection = document.getElementById('stalledSection');
    const hasStalled = stalled && (stalled.mine.length > 0 || stalled.observed.length > 0);
    if (stalledSection) stalledSection.classList.toggle('hidden', !hasStalled);

    if (hasStalled) {
        const mineEl = document.getElementById('stalledMineList');
        if (mineEl) mineEl.innerHTML = stalled.mine.map(s => stalledCardHTML(s, 'mine')).join('');

        const obsEl = document.getElementById('stalledObservedList');
        if (obsEl) obsEl.innerHTML = stalled.observed.map(s => stalledCardHTML(s, 'observed')).join('');
    }
}

// Why: requester→assignee is the primary info, so mine/observed differ only by bar color.
function stalledCardHTML(s: StalledItem, kind: 'mine' | 'observed'): string {
    return `<div class="c-task-card c-task-card--stalled c-task-card--stalled-${kind}">
                <span class="c-task-card__parties">
                    <span class="c-task-card__party">${escapeHTML(s.requester)}</span>
                    <span class="c-task-card__arrow">→</span>
                    <span class="c-task-card__party c-task-card__party--assignee">${escapeHTML(s.assignee)}</span>
                </span>
                <span class="c-task-card__task">${escapeHTML(s.task)}</span>
                <span class="c-task-card__days">D+${Number(s.days_stalled)}</span>
            </div>`;
}
