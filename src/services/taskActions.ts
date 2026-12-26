import {
    state, updateStats, setTaskSelection, deleteTaskFromState, updateTaskStatusInState,
    updateSubtaskStateInState, applyTaskCompletion, getTaskById, upsertItem,
} from '../state';
import { renderMessages, showToast, removeTaskNode, updateMessageCard } from '../renderer';
import { updateMergeBar } from '../renderers/merge-tasks';
import { api } from '../api';
import { I18N_DATA } from '../locales';
import { archive } from '../archive';
import { modals } from '../modals';
import { events, EVENTS } from '../events';
import { safeAsync } from '../utils';
import { I18nDictionary, MessageHandlers, MessageEditPatch } from '../types';
import { fetchMessages, beginTaskMutation, endTaskMutation } from './messageSync';

async function setTaskDone(idStr: string, done: boolean): Promise<void> {
    const id = Number(idStr);
    const snapshot = getTaskById(id);
    if (!snapshot || !beginTaskMutation(id)) return;
    updateTaskStatusInState(id, done);
    const optimistic = getTaskById(id);
    if (optimistic) updateMessageCard(optimistic);
    try {
        const result = await api.toggleDone(idStr, done);
        if (result.user) updateStats(result.user);
        if (result.task) applyTaskCompletion(id, result.task);
        const task = getTaskById(id);
        if (task) updateMessageCard(task);
        if (done) events.emit(EVENTS.TASK_COMPLETED, { id: idStr, result });
    } catch {
        showToast(state.currentLang === 'ko' ? '상태 업데이트 실패' : 'Failed to update status', 'error');
        applyTaskCompletion(id, snapshot);
        const task = getTaskById(id);
        if (task) updateMessageCard(task);
    } finally {
        endTaskMutation(id);
    }
}

export const taskHandlers: MessageHandlers = {
    onToggleDone: safeAsync(setTaskDone, { triggerAuthOverlay: true }),

    onDeleteTask: safeAsync(async (idStr: string) => {
        const id = Number(idStr);
        const oldTask = getTaskById(id);
        if (!oldTask) return;

        // 1. Optimistic Removal
        deleteTaskFromState(id);
        removeTaskNode(id);

        try {
            const result = await api.deleteTask(idStr);
            if (result && result.user) updateStats(result.user);
            if (archive.isVisible()) archive.fetch();
        } catch {
            // 2. Rollback on Failure
            showToast(state.currentLang === 'ko' ? '삭제 실패' : 'Delete failed', 'error');
            // Restore in state
            if (oldTask.category === 'requested') {
                state.messages.delegated = upsertItem(state.messages.delegated, oldTask);
            } else if (oldTask.category === 'personal') {
                state.messages.inbox = upsertItem(state.messages.inbox, oldTask);
            } else {
                state.messages.reference = upsertItem(state.messages.reference, oldTask);
            }
            // Since it was removed from DOM, we need to trigger a re-render or re-insert
            // Full re-render is safest for rollback
            renderMessages(state.messages);
        }
    }, { triggerAuthOverlay: true }),
    onShowOriginal: safeAsync(async (id: string) => {
        const data = await api.fetchOriginalMessage(id);
        const lang = state.currentLang || 'en';
        const i18n = (I18N_DATA as I18nDictionary)[lang] || (I18N_DATA as I18nDictionary)['en'];
        const msg = (data && data.original_text) ? data.original_text : i18n.originalNotAvailable;
        modals.showOriginalModal(msg!);
    }, { triggerAuthOverlay: true }),
    onMapAlias: (name: string) => {
        window.dispatchEvent(new CustomEvent('openAliasMapping', {
            detail: { name }
        }));
    },
    onConfirmCandidate: safeAsync(async (idStr: string) => setTaskDone(idStr, true), { triggerAuthOverlay: true }),
    onDismissCandidate: safeAsync(async (idStr: string) => {
        const id = Number(idStr);
        const task = getTaskById(id);
        if (!task) return;
        try {
            await api.dismissCompletionCandidate(idStr);
            // Why: drop the candidate from in-state metadata so the banner clears without a refetch.
            const raw = task.metadata;
            const meta: Record<string, unknown> = typeof raw === 'string'
                ? (JSON.parse(raw || '{}') as Record<string, unknown>)
                : { ...(raw as Record<string, unknown> || {}) };
            delete meta.completion_candidate;
            task.metadata = meta;
            renderMessages(state.messages);
        } catch {
            showToast(state.currentLang === 'ko' ? '처리 실패' : 'Failed to dismiss', 'error');
        }
    }, { triggerAuthOverlay: true }),
    // Why: confirming parks the task in the archive "Excluded" tab, so the card leaves at once.
    onConfirmExclusion: safeAsync(async (idStr: string) => {
        const id = Number(idStr);
        if (!getTaskById(id)) return;
        try {
            const result = await api.confirmExclusion(idStr);
            if (result && result.user) updateStats(result.user);
            deleteTaskFromState(id);
            renderMessages(state.messages);
            showToast(state.currentLang === 'ko' ? '추적에서 제외되었습니다' : 'Excluded from tracking', 'success');
        } catch {
            showToast(state.currentLang === 'ko' ? '처리 실패' : 'Failed to exclude', 'error');
        }
    }, { triggerAuthOverlay: true }),
    onDismissExclusion: safeAsync(async (idStr: string) => {
        const id = Number(idStr);
        const task = getTaskById(id);
        if (!task) return;
        try {
            await api.dismissExclusionCandidate(idStr);
            // Why: drop the candidate from in-state metadata so the banner clears without a refetch.
            const raw = task.metadata;
            const meta: Record<string, unknown> = typeof raw === 'string'
                ? (JSON.parse(raw || '{}') as Record<string, unknown>)
                : { ...(raw as Record<string, unknown> || {}) };
            delete meta.exclusion_candidate;
            task.metadata = meta;
            renderMessages(state.messages);
        } catch {
            showToast(state.currentLang === 'ko' ? '처리 실패' : 'Failed to dismiss', 'error');
        }
    }, { triggerAuthOverlay: true }),
    onSelectTask: (id: number, selected: boolean) => {
        setTaskSelection(id, selected);
        updateMergeBar();
    },
    // Why: PATCH returns no body, so only a refetch picks up derived fields (deadline_date).
    onEditSave: safeAsync(async (idStr: string, patch: MessageEditPatch) => {
        const id = Number(idStr);
        try {
            await api.patchMessageDetails({ id, ...patch });
            await fetchMessages(true);
        } catch {
            showToast(state.currentLang === 'ko' ? '수정 실패' : 'Failed to update task', 'error');
        }
    }, { triggerAuthOverlay: true }),
    onToggleSubtask: safeAsync(async (taskIdStr: string, subtaskIndex: number, done: boolean) => {
        const id = Number(taskIdStr);
        const snapshot = getTaskById(id);
        if (!snapshot?.subtasks?.[subtaskIndex] || !beginTaskMutation(id)) return;
        updateSubtaskStateInState(id, subtaskIndex, done);
        const optimistic = getTaskById(id);
        if (optimistic) updateMessageCard(optimistic);
        try {
            const result = await api.toggleSubtask(taskIdStr, subtaskIndex, done);
            if (result.user) updateStats(result.user);
            if (result.task) applyTaskCompletion(id, result.task);
            const task = getTaskById(id);
            if (task) updateMessageCard(task);
        } catch {
            showToast(state.currentLang === 'ko' ? '서브태스크 업데이트 실패' : 'Failed to update subtask', 'error');
            applyTaskCompletion(id, snapshot);
            const task = getTaskById(id);
            if (task) updateMessageCard(task);
        } finally {
            endTaskMutation(id);
        }
    }, { triggerAuthOverlay: true })
};
