import { I18N_DATA } from './locales';
import { TimeService, escapeHTML } from './utils';
import { state } from './state';
import { marked } from 'marked';
import { calloutExtension } from './guide/callouts';
import { safeMarkdownExtension } from './utils/safe-markdown';

marked.use({ breaks: true, gfm: true });
marked.use(safeMarkdownExtension);
marked.use(calloutExtension);

/**
 * @file logic.ts
 * @description Pure functions for data processing, sorting, and classification.
 */

import { Message, I18nDictionary, IReportData, ParsedVisualization } from './types';
import { TASK_CATEGORIES } from './constants';

/** 완료된 업무가 대시보드에 노출되는 기준일 (보관함 이관 기준) */
export const getArchiveThresholdDays = (): number => state.archiveThresholdDays || 7;

/**
 * Sorts and filters messages based on the current search query.
 */
export function sortAndSearchMessages(messages: Message[], searchQuery: string): Message[] {
    if (!messages) return [];

    const now = new Date();
    const thresholdDays = getArchiveThresholdDays();
    const q = searchQuery ? searchQuery.toLowerCase() : '';

    return messages.filter(m => {
        // 1. Archive threshold check
        if (m.done) {
            const ts = m.completed_at || m.timestamp || m.created_at;
            if (ts && TimeService.getDiffInDays(new Date(ts), now) > thresholdDays) {
                return false;
            }
        }

        // 2. Filter by Search Query
        if (q) {
            const taskStr = (m.task || "").toLowerCase();
            const reqStr = (m.requester || "").toLowerCase();
            if (!taskStr.includes(q) && !reqStr.includes(q)) return false;
        }

        return true;
    }).sort((a, b) => {
        // 1순위 정렬: 완료된(done) 업무는 맨 아래로 강제 이동
        if (a.done !== b.done) {
            return a.done ? 1 : -1;
        }
        // 2순위 정렬: 생성일 기준 최신순
        const tsA = a.timestamp || a.created_at || "0";
        const tsB = b.timestamp || b.created_at || "0";
        return new Date(tsB).getTime() - new Date(tsA).getTime();
    });
}

/**
 * Returns the count of active messages (not done, not deleted).
 * Why: Derived state for UI counters to show only actionable tasks.
 */
export function getActiveCount(messages: Message[] | undefined): number {
    if (!messages) return 0;
    return messages.filter(m => !m.done && !m.is_deleted).length;
}



/**
 * Generates continuous heatmap data for the last X days.
 */
export interface HeatmapHistoryPoint {
    date: string;
    counts: Record<string, number>;
}

export interface HeatmapCell {
    date: string;
    count: number;
    counts: Record<string, number>;
    level: number;
}

export function generateHeatmapData(history: HeatmapHistoryPoint[], days: number = 30): HeatmapCell[] {
    const historyMap: Record<string, { total: number; counts: Record<string, number> }> = {};
    if (history && Array.isArray(history)) {
        history.forEach(p => {
            if (!p.date || !p.counts) return;
            const sum = Object.values(p.counts).reduce((a, b) => a + (Number(b) || 0), 0);
            historyMap[p.date] = { total: sum, counts: p.counts };
        });
    }

    const today = new Date();
    today.setHours(0, 0, 0, 0);

    return Array.from({ length: days }, (_, i) => {
        const d = new Date(today);
        d.setDate(d.getDate() - (days - 1 - i));
        const ds = TimeService.getLocalDateString(d);
        const data = historyMap[ds] || { total: 0, counts: {} };
        return { date: ds, count: data.total, counts: data.counts, level: calculateHeatmapLevel(data.total) };
    });
}


/**
 * Calculates activity level for heatmap.
 */
export function calculateHeatmapLevel(count: number): number {
    if (count <= 0) return 0;
    if (count < 3) return 1;
    if (count < 5) return 2;
    if (count < 8) return 3;
    return 4;
}

export interface TimeSeriesEntry {
    date: string;
    counts: Record<string, number>;
    total: number;
    cumulative: number;
}

/**
 * Processes raw completion history into a continuous timeline.
 */
export function processTimeSeriesData(history: { date: string; counts: Record<string, number> }[], days: number): TimeSeriesEntry[] {
    const result: TimeSeriesEntry[] = [];
    const today = new Date();
    today.setHours(0, 0, 0, 0);

    const historyMap: Record<string, Record<string, number>> = {};
    let cumulative = 0;

    if (history && Array.isArray(history)) {
        const cutoffDate = new Date(today);
        cutoffDate.setDate(cutoffDate.getDate() - days);
        const cutoffStr = TimeService.getLocalDateString(cutoffDate);

        history.forEach(item => {
            historyMap[item.date] = item.counts || {};
            if (item.date < cutoffStr) {
                const values = Object.values(item.counts || {}) as number[];
                cumulative += values.reduce((a: number, b: number) => a + b, 0);
            }
        });
    }

    for (let i = days - 1; i >= 0; i--) {
        const d = new Date(today);
        d.setDate(d.getDate() - i);
        const dateStr = TimeService.getLocalDateString(d);

        const counts = historyMap[dateStr] || {};
        const values = Object.values(counts) as number[];
        const total = values.reduce((a: number, b: number) => a + b, 0);

        cumulative += total;

        result.push({
            date: dateStr, counts, total, cumulative
        });
    }

    return result;
}

/**
 * Gets the deadline badge HTML based on a scheduled event date (YYYY-MM-DD).
 * Shows urgency relative to today: today / tomorrow / D-N (2-7 days) / past.
 */
export function getDeadlineBadge(deadline: string | undefined, isDone: boolean, lang: string = 'ko', inferred = false): string {
    if (isDone || !deadline) return '';

    const i18n = (I18N_DATA as I18nDictionary)[lang] || (I18N_DATA as I18nDictionary)['ko'];
    const inferredAttr = inferred ? ` title="${i18n.deadlineInferred ?? 'AI-inferred date'}"` : '';
    const inferredClass = inferred ? ' c-badge--inferred' : '';
    const todayStr = new Date().toISOString().slice(0, 10);
    const today = new Date(todayStr);
    const target = new Date(deadline.slice(0, 10));
    if (isNaN(target.getTime())) return '';

    const diffDays = Math.round((target.getTime() - today.getTime()) / 86400000);

    if (diffDays === 0) {
        return `<span class="c-badge c-badge--deadline-today${inferredClass}"${inferredAttr}>${i18n.deadlineToday ?? '오늘'}</span>`;
    }
    if (diffDays === 1) {
        return `<span class="c-badge c-badge--deadline-tomorrow${inferredClass}"${inferredAttr}>${i18n.deadlineTomorrow ?? '내일'}</span>`;
    }
    if (diffDays >= 2 && diffDays <= 7) {
        return `<span class="c-badge c-badge--deadline-soon${inferredClass}"${inferredAttr}>${i18n.deadlineSoon ?? 'D-'}${diffDays}</span>`;
    }
    if (diffDays < 0 && diffDays >= -7) {
        return `<span class="c-badge c-badge--deadline-past${inferredClass}"${inferredAttr}>${i18n.deadlinePast ?? '지남'}</span>`;
    }
    return '';
}

const CATEGORY_LABELS: Record<string, { ko: string; en: string }> = {
    TASK: { ko: '업무', en: 'Task' },
    POLICY: { ko: '정책', en: 'Policy' },
    QUERY: { ko: '질문', en: 'Question' },
    PROMISE: { ko: '약속', en: 'Promise' },
    WAITING: { ko: '대기', en: 'Waiting' },
};

/**
 * Why: shared category <option> markup for both the inline task-card edit form and
 * the manual add-task panel -- keeps the 5 closed category labels in one place.
 *
 * Why the legacy-value branch: a task carrying a value outside the 5 closed enum
 * values (e.g. the legacy "shared" category, see message-card.ts isShared) would
 * otherwise have no matching <option>, so the browser silently falls back to
 * selectedIndex 0 ("TASK"). Left unhandled, an untouched dropdown then reads as a
 * user-made "shared" -> "TASK" edit, corrupting the task and recording a false
 * category-correction learning observation. Prepending the raw value as its own
 * selected option keeps the round-trip lossless until the user explicitly changes it.
 */
export function getCategoryOptionsHtml(selected: string, lang: string): string {
    const options = TASK_CATEGORIES.map(cat => {
        const label = lang === 'ko' ? CATEGORY_LABELS[cat].ko : CATEGORY_LABELS[cat].en;
        return `<option value="${cat}" ${cat === selected ? 'selected' : ''}>${label}</option>`;
    });

    if (selected && !(TASK_CATEGORIES as readonly string[]).includes(selected)) {
        const escaped = escapeHTML(selected);
        options.unshift(`<option value="${escaped}" selected>${escaped}</option>`);
    }

    return options.join('');
}

/**
 * Custom markdown to HTML parser for release notes and descriptions.
 * Uses marked.js with line breaks enabled for better consistency with AI output.
 */
export function parseMarkdown(text: string): string {
    if (!text) return '';
    return marked.parse(text) as string;
}


/**
 * Why: Returns the appropriate task description based on language availability.
 * Follows English-First with Korean fallback strategy.
 */
export function getDisplayTask(m: Message, lang?: string): string {
    const targetLang = lang || 'en';
    
    // 1. If translation exists (and not in EN tab), use it.
    // Why: m.task_ko is the JIT translation slot for current UI language.
    if (targetLang !== 'en' && m.task_ko) {
        return m.task_ko;
    }
    
    // 2. Default to Canonical English (task_en or task)
    return m.task_en || m.task || "";
}

/**
 * Why: Mirror of backend parseTranslatedText — a stored translation is either plain text
 * or a {t, s} JSON payload carrying the main task plus per-subtask translations.
 */
export function parseTranslatedText(raw: string): { task: string; subtasks: string[] } {
    if (!raw || raw[0] !== '{') return { task: raw, subtasks: [] };
    try {
        const p = JSON.parse(raw) as { t?: string; s?: string[] };
        return { task: p.t ?? raw, subtasks: p.s ?? [] };
    } catch {
        return { task: raw, subtasks: [] };
    }
}

export interface RawReportInput {
    id?: number | string;
    user_email?: string;
    start_date?: string;
    end_date?: string;
    report_summary?: string;
    translations?: Record<string, string>;
    visualization?: string | ParsedVisualization;
    visualization_data?: string | ParsedVisualization;
    is_truncated?: boolean | number;
    status?: IReportData['status'];
    created_at?: string;
}

/**
 * Why: Normalizes raw report data with safe JSON parsing for visualization.
 */
export function normalizeReportData(data: RawReportInput | null | undefined): IReportData {
    if (!data) return {} as IReportData;

    let viz: ParsedVisualization = { nodes: [], links: [] };
    const rawViz = data.visualization || data.visualization_data;

    if (typeof rawViz === 'string' && rawViz.trim()) {
        try { viz = JSON.parse(rawViz); } catch { /* Fallback */ }
    } else if (rawViz && typeof rawViz === 'object') {
        viz = rawViz as ParsedVisualization;
    }

    const reportSummary = data.report_summary || "";

    return {
        id: Number(data.id),
        user_email: data.user_email || "",
        start_date: data.start_date || "",
        end_date: data.end_date || "",
        report_summary: reportSummary,
        translations: data.translations || {},
        visualization_data: viz,
        is_truncated: Boolean(data.is_truncated),
        status: data.status || "completed",
        created_at: data.created_at || ""
    };
}

/**
 * Why: Language-aware summary extractor with fallback.
 */
export function getReportSummary(report: IReportData, lang: string): string {
    if (!report) return "";
    if (report.translations && report.translations[lang]) {
        return report.translations[lang];
    }
    return report.report_summary || "";
}
