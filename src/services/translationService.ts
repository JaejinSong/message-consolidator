import { api } from '../api';
import { state, getTaskById } from '../state';
import { getVisibleUntranslatedIds, updateMessageCard } from '../renderer';
import { parseTranslatedText } from '../logic';
import { getErrorMessage } from '../utils';

// Why: batch only visible cards, so language switches and transitions stay cheap.
export function triggerBatchTranslation(): void {
    const ids = getVisibleUntranslatedIds();
    if (ids.length === 0) return;

    const targetLang = state.currentLang || 'en';
    if (targetLang === 'en') return;

    const messages = state.messages;
    const findMsg = (id: number, sourceTitle?: string) => {
        if (state.currentLang !== targetLang || state.messages !== messages) return undefined;
        const message = getTaskById(id);
        return sourceTitle === undefined || message?.task === sourceTitle ? message : undefined;
    };

    // Mark translating + show spinner immediately (also prevents duplicate triggers)
    ids.forEach(id => {
        const m = findMsg(id);
        if (m) { m.is_translating = true; updateMessageCard(m); }
    });

    // Merge each translation into state and repaint that card as it arrives (progressive).
    ids.forEach(id => {
        const sourceTitle = findMsg(id)?.task;
        if (sourceTitle === undefined) return;
        api.requestTranslation(id, targetLang, sourceTitle)
            .then(raw => {
                const m = findMsg(id, sourceTitle);
                if (!m) return;
                if (raw) {
                    // Why: mirrors backend ApplyTranslations; task_ko marks the card translated so polls skip it.
                    const { task, subtasks } = parseTranslatedText(raw);
                    m.task = task;
                    m.task_ko = task;
                    if (subtasks.length && m.subtasks && m.subtasks.length === subtasks.length) {
                        subtasks.forEach((st, j) => { m.subtasks![j].task = st; });
                    }
                }
                m.is_translating = false;
                updateMessageCard(m);
            })
            .catch(err => {
                const m = findMsg(id, sourceTitle);
                if (!m) return;
                m.is_translating = false;
                m.translation_error = getErrorMessage(err);
                updateMessageCard(m);
                console.error('[I18N] translation failed', id, err);
            });
    });
}
