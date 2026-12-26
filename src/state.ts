/**
 * @file state.ts
 * @description Centralized application state management with TypeScript.
 */

import { AppState, UserProfile, CategorizedMessages, IReportData, Message } from './types';
import { STORAGE_KEYS, storage } from './storage';

export const state: AppState = {
    userProfile: { email: "", picture: "", name: "", points: 0, streak: 0, streak_freezes: 0 },
    currentLang: storage.get(STORAGE_KEYS.LANG, 'en'),
    currentTheme: storage.get(STORAGE_KEYS.THEME, 'dark'),
    waConnected: false,
    gmailConnected: false,
    archivePage: 1,
    archiveLimit: 20,
    archiveSearch: "",
    archiveSort: '',
    archiveOrder: 'DESC',
    archiveTotalCount: 0,
    archiveThresholdDays: 7,
    staleThresholdWorkingDays: 3,
    archiveStatus: 'all',
    messages: { inbox: [], delegated: [], reference: [] },
    taskSearchQuery: '',
    isTaskSearchResult: false,
    userStats: null,
    selectedTaskIds: new Set<number>(),
    reports: {},
    reportHistory: [],
    isFetchingMessages: false,
    isFetchingStatus: false,
    deadlineFilter: 'all',
};

/**
 * Updates application language and persists to localStorage.
 */
export const updateLang = (lang: string): void => {
    state.currentLang = lang;
    storage.set(STORAGE_KEYS.LANG, lang);
};

/**
 * Updates application theme and persists to localStorage.
 */
export const updateTheme = (theme: string): void => {
    state.currentTheme = theme;
    storage.set(STORAGE_KEYS.THEME, theme);
};

/**
 * Updates user statistics and profile information.
 */
export const updateStats = (user: Partial<UserProfile> | null): void => {
    if (!user) return;
    if (user.archive_days !== undefined) {
        state.archiveThresholdDays = user.archive_days;
    }
    if (user.stale_threshold_working_days !== undefined && user.stale_threshold_working_days > 0) {
        state.staleThresholdWorkingDays = user.stale_threshold_working_days;
    }
    state.userProfile = { ...state.userProfile, ...user } as UserProfile;
};

/**
 * Updates the global messages list.
 * Why: Ensuring idempotency by replacing the entire categorized object, 
 * as it's the single source of truth from the backend. 
 */
export const updateMessages = (messages: CategorizedMessages): void => {
    const raw = messages || { inbox: [], delegated: [], reference: [] };
    state.messages = {
        inbox:     Array.isArray(raw.inbox)     ? raw.inbox     : [],
        delegated: Array.isArray(raw.delegated) ? raw.delegated : [],
        reference: Array.isArray(raw.reference) ? raw.reference : [],
    };
};

/**
 * Generic Upsert Utility for state arrays.
 * Why: Preventing duplicates by checking for existing IDs before insertion.
 */
export function upsertItem<T extends { id: string | number }>(collection: T[], item: T): T[] {
    const index = collection.findIndex(i => i.id === item.id);
    if (index === -1) {
        return [...collection, item];
    }
    const next = [...collection];
    next[index] = { ...next[index], ...item };
    return next;
}

/**
 * Explicitly sets or toggles a task selection.
 */
export const setTaskSelection = (id: number, isSelected: boolean): void => {
    if (isSelected) {
        state.selectedTaskIds.add(id);
        console.log(`[DEBUG] state.ts - Task ${id} ADDED. Total: ${state.selectedTaskIds.size}`);
    } else {
        state.selectedTaskIds.delete(id);
        console.log(`[DEBUG] state.ts - Task ${id} REMOVED. Total: ${state.selectedTaskIds.size}`);
    }
};

/**
 * Clears all current task selections.
 */
export const clearTaskSelection = (): void => {
    state.selectedTaskIds.clear();
};

/**
 * Why: Upserts a report into the indexed state for O(1) retrieval by date range.
 */
export const upsertReport = (report: IReportData): void => {
    if (!report.start_date || !report.end_date) return;
    const key = `${report.start_date}_${report.end_date}`;
    state.reports[key] = { ...state.reports[key], ...report };
};

/**
 * Updates the report history metadata list.
 */
export const updateReportHistory = (history: IReportData[]): void => {
    state.reportHistory = history || [];
};

/**
 * Why: Removes a report from the indexed state cache to ensure data consistency after deletion.
 */
export const removeReportFromState = (startDate: string, endDate: string): void => {
    const key = `${startDate}_${endDate}`;
    if (state.reports[key]) {
        delete state.reports[key];
    }
};

/**
 * Why: Deletes a task from all internal state collections.
 * Use for Optimistic UI updates to avoid full state replacement.
 */
export const deleteTaskFromState = (id: number): void => {
    state.messages.inbox     = state.messages.inbox.filter(m => m.id !== id);
    state.messages.delegated = state.messages.delegated.filter(m => m.id !== id);
    state.messages.reference = state.messages.reference.filter(m => m.id !== id);
};

/**
 * Why: Updates task completion status in all relevant state collections.
 */
export const applyTaskCompletion = (id: number, source: Message): void => {
    const update = (m: Message): Message => {
        if (m.id !== id) return m;
        const subtasks = source.subtasks && m.subtasks && source.subtasks.length === m.subtasks.length
            && source.subtasks.every((subtask, index) => typeof subtask.task === 'string' && typeof subtask.done === 'boolean' && typeof m.subtasks![index]?.task === 'string')
            ? source.subtasks.map((subtask, index) => ({ ...subtask, task: m.subtasks![index].task }))
            : source.subtasks;
        return { ...m, done: source.done, completed_at: source.completed_at, metadata: source.metadata, subtasks };
    };
    state.messages.inbox = state.messages.inbox.map(update);
    state.messages.delegated = state.messages.delegated.map(update);
    state.messages.reference = state.messages.reference.map(update);
};

export const updateTaskStatusInState = (id: number, done: boolean): void => {
    const update = (m: Message) => m.id === id ? { ...m, done, completed_at: done ? new Date().toISOString() : undefined } : m;
    state.messages.inbox     = state.messages.inbox.map(update);
    state.messages.delegated = state.messages.delegated.map(update);
    state.messages.reference = state.messages.reference.map(update);
};

/**
 * Why: Updates a specific subtask's completion status in all relevant state collections.
 */
export const updateSubtaskStateInState = (taskId: number, subtaskIndex: number, done: boolean): void => {
    const update = (m: Message) => {
        if (m.id !== taskId || !m.subtasks) return m;
        const nextSubtasks = [...m.subtasks];
        if (nextSubtasks[subtaskIndex]) {
            nextSubtasks[subtaskIndex] = { ...nextSubtasks[subtaskIndex], done };
        }
        return { ...m, subtasks: nextSubtasks };
    };
    state.messages.inbox     = state.messages.inbox.map(update);
    state.messages.delegated = state.messages.delegated.map(update);
    state.messages.reference = state.messages.reference.map(update);
};

export const getTaskById = (id: number): Message | undefined => {
    const all = [...state.messages.inbox, ...state.messages.delegated, ...state.messages.reference];
    return all.find(m => m.id === id);
};
