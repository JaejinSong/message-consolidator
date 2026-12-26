import { escapeHTML, TimeService } from '../utils';
import { ICONS } from '../icons';
import { getDeadlineBadge, getDisplayTask, getCategoryOptionsHtml } from '../logic';
import { I18N_DATA } from '../locales';
import { I18nDictionary, Message } from '../types';
import { renderSourceList } from '../renderers/task-renderer';
import { ASSIGNEE_SHARED } from '../constants';
import { parseTaskContext } from '../logic/task-context';

export type MessageCardProps = Message & {
    lang: string;
    isSelected?: boolean;
    currentUserNames?: string[];
    staleThresholdWorkingDays?: number;
};

/**
 * Why: Safely parses metadata from either string or object format.
 * Returns Record<string, unknown> — readers must narrow individual fields before use.
 */
function parseMetadata(metadata: unknown): Record<string, unknown> | null {
    if (!metadata) return null;
    if (typeof metadata === 'object') return metadata as Record<string, unknown>;
    if (typeof metadata !== 'string') return null;
    try {
        const parsed: unknown = JSON.parse(metadata);
        if (parsed && typeof parsed === 'object') return parsed as Record<string, unknown>;
        return null;
    } catch {
        return null;
    }
}

/**
 * Why: Implementation of a Pure Component for message rendering that strictly adheres to BEM and rem units.
 * Decouples rendering logic from the main application state to allow for independent testing.
 */
export function MessageCard(props: MessageCardProps): string {
    const { id, source, source_channels, room, is_translating, requester, assignee, task, timestamp, created_at, updated_at, done, category, metadata: rawMetadata, lang, translation_error, has_original, assigned_to, subtasks, isSelected, currentUserNames, deadline, staleThresholdWorkingDays } = props;

    const isSelf = (name: string | undefined): boolean =>
        !!name && !!currentUserNames?.length &&
        currentUserNames.some(n => n.toLowerCase() === name.toLowerCase());

    const selfTag = `<span class="c-message-card__self-tag" title="나">✦</span>`;

    // Unified translating state (support legacy and new fields)
    const translating = is_translating;
    const displayTask = getDisplayTask(props, lang);
    
    // Why: Ensure time is extracted from either timestamp or created_at.
    const rawTime = String(timestamp || created_at || "");
    const i18n = (I18N_DATA as I18nDictionary)[lang] || (I18N_DATA as I18nDictionary)['ko'];
    const displayTime = TimeService.formatDisplayTime(rawTime, lang);
    const updatedRaw = String(updated_at || "");
    const updatedDisplay = updatedRaw && updatedRaw !== rawTime
        ? TimeService.formatDisplayTime(updatedRaw, lang)
        : "";
    const deadlineBadge = getDeadlineBadge(deadline, done, lang);
    const contextSnippets = parseTaskContext(props.consolidated_context);

    const metadata = parseMetadata(rawMetadata);
    const isContextQuery = !!metadata?.is_context_query;
    const constraints = Array.isArray(metadata?.constraints) ? metadata.constraints : [];
    const isSlackThreadResolved = !!metadata?.slack_thread_resolved;

    const modifierClass = [
        done ? 'c-message-card--done' : '',
        translating ? 'c-message-card--loading' : '',
        category === 'POLICY' ? 'c-message-card--policy' : '',
        category === 'QUERY' ? 'c-message-card--query' : '',
        isContextQuery ? 'c-message-card--context' : '',
        assignee === ASSIGNEE_SHARED ? 'c-message-card--shared' : ''
    ].filter(Boolean).join(' ');

    const isShared = assignee === ASSIGNEE_SHARED || category === 'shared';

    // Why: stall badge is purely view-side (backend has no per-task status column); compute from
    // created_at via the same working-day rule the prompt uses, gated to active non-shared tasks.
    let isStale = false;
    let staleAge = 0;
    if (!done && !isShared && staleThresholdWorkingDays && staleThresholdWorkingDays > 0) {
        const since = created_at || timestamp;
        if (since) {
            const d = new Date(since);
            if (!isNaN(d.getTime())) {
                staleAge = TimeService.getWorkingDaysSince(d);
                isStale = staleAge >= staleThresholdWorkingDays;
            }
        }
    }
    const staleBadgeHtml = isStale
        ? `<div class="c-message-card__badge c-message-card__badge--stale" title="${staleAge} ${lang === 'ko' ? '영업일 경과' : 'working days idle'}">⏳ ${lang === 'ko' ? '정체' : 'Stale'} · ${staleAge}d</div>`
        : '';

    const categoryBadgeHtml = category === 'POLICY' ? `<div class="c-message-card__badge c-message-card__badge--policy">${i18n.policyLabel || 'Policy'}</div>` : 
                             category === 'QUERY' ? `<div class="c-message-card__badge c-message-card__badge--query">${i18n.queryLabel || 'Question'}</div>` :
                             category === 'promise' ? `<div class="c-message-card__badge c-message-card__badge--promise">🤝 ${i18n.promise || '약속'}</div>` :
                             isShared ? `<div class="c-message-card__badge c-message-card__badge--shared">👥 ${i18n.sharedTag || 'Shared'}</div>` : '';

    const translatingBadgeHtml = translating ? `<span class="c-message-card__translating-badge" title="Translating...">⏳</span>` : '';

    const delegatedHtml = assigned_to ? `<div class="c-message-card__badge c-message-card__badge--delegated" title="Delegated Task">🔄 ${lang === 'ko' ? `@${escapeHTML(assigned_to)}에게 위임됨` : `Delegated to @${escapeHTML(assigned_to)}`}</div>` : '';
    const slackResolvedBadgeHtml = isSlackThreadResolved ? `<div class="c-message-card__badge c-message-card__badge--slack-resolved" title="${lang === 'ko' ? '비활성으로 인해 모니터링 종료' : 'Monitoring stopped due to inactivity'}">⏹️</div>` : '';

    // Why: confirm-first completion candidate — a cross-channel message was detected as
    // likely completing this task. Surface a one-tap confirm/dismiss banner; never auto-close.
    const candidate = metadata?.completion_candidate as { status?: string } | undefined;
    const hasPendingCandidate = !done && candidate?.status === 'pending';
    const completionCandidateHtml = hasPendingCandidate ? `
        <div class="c-message-card__completion-candidate" role="status">
            <span class="c-message-card__completion-candidate-label">${lang === 'ko' ? '✅ 다른 채널에서 완료된 것으로 보입니다 — 맞나요?' : '✅ Looks completed elsewhere — confirm?'}</span>
            <div class="c-message-card__completion-candidate-actions">
                <button class="c-message-card__cc-btn c-message-card__cc-btn--confirm" data-action="confirm-candidate">${lang === 'ko' ? '완료 확정' : 'Confirm done'}</button>
                <button class="c-message-card__cc-btn c-message-card__cc-btn--dismiss" data-action="dismiss-candidate">${lang === 'ko' ? '아니요' : 'Dismiss'}</button>
            </div>
        </div>
    ` : '';

    // Why: confirm-first tracking exclusion — the task has been unprocessed for 31+ days.
    // Completion candidate takes priority so the two banners never stack.
    const exclusionCand = metadata?.exclusion_candidate as { status?: string; days_stalled?: number } | undefined;
    const hasPendingExclusion = !done && !hasPendingCandidate && exclusionCand?.status === 'pending';
    // Why: metadata is copied from the model's JSON as is, so this "number" can carry markup.
    const exclusionDays = Number(exclusionCand?.days_stalled ?? 31) || 31;
    const exclusionCandidateHtml = hasPendingExclusion ? `
        <div class="c-message-card__completion-candidate c-message-card__completion-candidate--exclusion" role="status">
            <span class="c-message-card__completion-candidate-label">${lang === 'ko' ? `⏸️ ${exclusionDays}일 이상 멈춰있는 업무입니다 — 추적을 제외할까요?` : `⏸️ Idle for ${exclusionDays}+ days — exclude from tracking?`}</span>
            <div class="c-message-card__completion-candidate-actions">
                <button class="c-message-card__cc-btn c-message-card__cc-btn--confirm" data-action="confirm-exclusion">${lang === 'ko' ? '추적 제외' : 'Exclude'}</button>
                <button class="c-message-card__cc-btn c-message-card__cc-btn--dismiss" data-action="dismiss-exclusion">${lang === 'ko' ? '계속 추적' : 'Keep tracking'}</button>
            </div>
        </div>
    ` : '';

    const contextHtml = contextSnippets.length > 0 ? `
        <div class="task-context">
            ${ICONS.info}
            <div class="task-context__tooltip">
                <span class="task-context__title">Context Snippet</span>
                ${contextSnippets.map(s => `<div class="task-context__snippet">${escapeHTML(s)}</div>`).join('')}
            </div>
        </div>
    ` : '';

    const loadingOverlay = translating ? `
        <div class="c-message-card__loading-overlay">
            <div class="c-spinner c-spinner--sm"></div>
        </div>
    ` : '';

    const constraintsHtml = (category === 'POLICY' && constraints.length > 0) ? `
        <ul class="c-message-card__constraints">
            ${constraints.map(c => `<li class="c-message-card__constraint-item">${escapeHTML(c)}</li>`).join('')}
        </ul>
    ` : '';

    const doneCount = subtasks ? subtasks.filter(s => s.done).length : 0;
    const subtasksHtml = (subtasks && subtasks.length > 0) ? `
        <details class="c-message-card__subtasks-wrap">
            <summary class="c-message-card__subtasks-toggle">
                <span class="c-message-card__subtasks-label">
                    • ${subtasks.length}${lang === 'ko' ? '개 세부 업무' : ' subtasks'}
                    ${doneCount > 0 ? `<span class="c-message-card__subtasks-progress">(${doneCount}/${subtasks.length})</span>` : ''}
                </span>
            </summary>
            <ul class="c-message-card__subtasks">
                ${subtasks.map((s, idx) => `
                    <li class="c-message-card__subtask-item ${s.done ? 'c-message-card__subtask-item--done' : ''}"
                        data-action="toggle-subtask"
                        data-index="${idx}"
                        role="button"
                        tabindex="0">
                        <span class="c-message-card__subtask-check">${s.done ? '✅' : '•'}</span>
                        <span class="c-message-card__subtask-task">${escapeHTML(s.task)}</span>
                        ${s.assignee ? `<span class="c-message-card__subtask-assignee">${escapeHTML(s.assignee)}</span>` : ''}
                    </li>
                `).join('')}
            </ul>
        </details>
    ` : '';

    const isInvalid = !assignee || assignee === 'undefined' || assignee === 'unknown';

    // Why: legacy rows may carry the literal string "undefined"/"unknown" as assignee --
    // must not leak into the edit form's value/data-original attributes either.
    const editAssignee = isInvalid ? '' : assignee;

    // Why: inline correction form -- toggled purely via CSS on `.c-message-card--editing`
    // (see renderer.ts data-action="edit"), no re-render needed to enter/exit edit mode.
    const editFormHtml = `
        <div class="c-message-card__edit-form"
            data-original-task="${escapeHTML(task)}"
            data-original-assignee="${escapeHTML(editAssignee)}"
            data-original-deadline="${escapeHTML(deadline || '')}"
            data-original-category="${escapeHTML(category || 'TASK')}">
            <input type="text" class="c-input c-message-card__edit-input" data-field="task" value="${escapeHTML(task)}" placeholder="${lang === 'ko' ? '업무 제목' : 'Task title'}">
            <div class="c-message-card__edit-row">
                <input type="text" class="c-input c-message-card__edit-input" data-field="assignee" value="${escapeHTML(editAssignee)}" placeholder="${lang === 'ko' ? '담당자' : 'Assignee'}">
                <input type="text" class="c-input c-message-card__edit-input" data-field="deadline" value="${escapeHTML(deadline || '')}" placeholder="${lang === 'ko' ? '기한 (예: 이번 주 금요일)' : 'Deadline (e.g. this Friday)'}">
            </div>
            <select class="c-input c-message-card__edit-select" data-field="category">${getCategoryOptionsHtml(category || 'TASK', lang)}</select>
            <div class="c-message-card__edit-actions">
                <button type="button" class="c-btn c-btn--primary c-btn--sm" data-action="save-edit">${i18n.saveBtn || (lang === 'ko' ? '저장' : 'Save')}</button>
                <button type="button" class="c-btn c-btn--outline c-btn--sm" data-action="cancel-edit">${i18n.cancelBtn || (lang === 'ko' ? '취소' : 'Cancel')}</button>
            </div>
        </div>
    `;

    let assigneeHtml = '';
    if (isShared) {
        assigneeHtml = `<span class="c-message-card__assignee--shared">${i18n.sharedTag || 'Shared'}</span>`;
    } else {
        const assigneeName = isInvalid ? '-' : escapeHTML(assignee);
        const assigneeSelf = !isInvalid && isSelf(assignee) ? selfTag : '';
        assigneeHtml = `<span class="c-message-card__assignee--other">${assigneeName}${assigneeSelf}</span>`;
    }

    return `
        <div class="c-message-card ${modifierClass}" id="task-${id}" data-id="${id}">
            ${loadingOverlay}
            <div class="c-message-card__header">
                <div class="c-message-card__checkbox-wrapper">
                    <input type="checkbox" class="c-message-card__checkbox" data-action="select-task" data-id="${id}" ${isSelected ? 'checked' : ''}>
                </div>
                ${renderSourceList(source_channels, source)}
                <div class="c-message-card__room">${room ? `<span class="c-message-card__badge-room">${escapeHTML(room)}</span>` : '-'}</div>
                ${delegatedHtml}
                ${categoryBadgeHtml}
                ${staleBadgeHtml}
                ${slackResolvedBadgeHtml}
                <div class="c-message-card__actions">
                    ${has_original ? `<button class="c-message-card__action-btn view-original-btn" data-action="show-original" title="${i18n.viewOriginal || 'View Original'}">${ICONS.viewOriginal}</button>` : ''}
                    <button class="c-message-card__action-btn edit-btn" data-action="edit" title="${i18n.editBtn || (lang === 'ko' ? '수정' : 'Edit')}">${ICONS.edit}</button>
                    <button class="c-message-card__action-btn delete-btn" data-action="delete" title="${i18n?.delete || 'Delete'}">${ICONS.delete}</button>
                    <button class="c-message-card__action-btn c-message-card__action-btn--primary toggle-done-btn" data-action="toggle-done">
                        ${done ? '↩️' : '✅'}
                    </button>
                </div>
            </div>
            ${editFormHtml}
            ${completionCandidateHtml}
            ${exclusionCandidateHtml}

            <div class="c-message-card__body">
                <div class="c-message-card__title">
                    ${translation_error ? `<span class="c-message-card__error-hint" title="${escapeHTML(translation_error)}">⚠️</span>` : ''}
                    ${translatingBadgeHtml}
                    ${escapeHTML(displayTask)}
                    ${contextHtml}
                </div>
                ${constraintsHtml}
                ${subtasksHtml}
            </div>

            <div class="c-message-card__footer">
                <div class="c-message-card__info-group">
                    <div class="c-message-card__requester" title="Requester">
                        <span class="c-message-card__label">👤</span>
                        <strong class="c-message-card__name">${escapeHTML(requester)}${isSelf(requester) ? selfTag : ''}</strong>
                        <button class="c-message-card__inline-action map-alias-btn"
                                data-action="map-alias" 
                                data-name="${escapeHTML(requester)}" 
                                data-source="${escapeHTML(source)}" 
                                title="Map User">🔗</button>
                    </div>
                    <div class="c-message-card__assignee" title="Assignee">
                        <span class="c-message-card__label">🛠️</span>
                        ${assigneeHtml}
                    </div>
                </div>
                
                <div class="c-message-card__time-group">
                    <div class="c-message-card__timestamp">${escapeHTML(displayTime)}</div>
                    ${updatedDisplay ? `<div class="c-message-card__updated" title="Last update">↻ ${escapeHTML(updatedDisplay)}</div>` : ''}
                    ${deadlineBadge ? `<div class="c-message-card__deadline">${deadlineBadge}</div>` : ''}
                </div>
            </div>
        </div>
    `;
}
