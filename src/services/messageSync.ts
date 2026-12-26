import { api } from '../api';
import { state, updateStats, updateMessages } from '../state';
import { renderMessages, showToast } from '../renderer';
import { safeAsync, getErrorMessage } from '../utils';
import { CategorizedMessages, UserProfile } from '../types';
import { triggerBatchTranslation } from './translationService';

// Why: guards here keep a late list response from overwriting newer local state.
let messageRequestSeq = 0;
let mutationGeneration = 0;
const pendingTaskUpdates = new Set<number>();

export function invalidatePendingFetches(): void {
    ++messageRequestSeq;
}

export function beginTaskMutation(id: number): boolean {
    if (pendingTaskUpdates.has(id)) return false;
    pendingTaskUpdates.add(id);
    mutationGeneration++;
    return true;
}

export function endTaskMutation(id: number): void {
    pendingTaskUpdates.delete(id);
    mutationGeneration++;
}

export const fetchMessages = safeAsync(async (bypassVisibility: boolean = false) => {
    if (!bypassVisibility && (state.isFetchingMessages || document.hidden)) return;

    const seq = ++messageRequestSeq;
    const generation = mutationGeneration;
    const query = state.taskSearchQuery;
    const lang = state.currentLang;
    const useFts = [...query.trim()].length >= 3;
    state.isFetchingMessages = true;
    try {
        const data: CategorizedMessages & { messages?: CategorizedMessages, user?: UserProfile } = useFts
            ? await api.searchActiveMessages(query, lang)
            : await api.fetchMessages(lang);
        if (seq !== messageRequestSeq || generation !== mutationGeneration || pendingTaskUpdates.size > 0) return;

        const categorized = data.messages || data;
        if (!useFts && 'user' in data && data.user) updateStats(data.user);
        state.isTaskSearchResult = useFts;
        updateMessages(categorized);
        renderMessages(state.messages);
        triggerBatchTranslation();
    } catch (error) {
        if (seq !== messageRequestSeq) return;
        throw error;
    } finally {
        if (seq === messageRequestSeq) state.isFetchingMessages = false;
    }
}, {
    triggerAuthOverlay: true,
    onError: error => showToast(getErrorMessage(error), 'error'),
});
