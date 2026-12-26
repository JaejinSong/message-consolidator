import { state, clearTaskSelection } from '../state';
import { renderMessages, showToast } from '../renderer';
import { api } from '../api';
import { escapeHTML, getErrorMessage } from '../utils';

export const updateMergeBar = () => {
    const bar = document.getElementById('mergeSelectionBar');
    const countEl = document.getElementById('mergeBarCount');
    const count = state.selectedTaskIds.size;
    
    if (count >= 2) {
        bar?.classList.remove('hidden');
        if (countEl) countEl.textContent = count.toString();
    } else {
        bar?.classList.add('hidden');
    }
};

export function initMergeControls(onMerged: () => void): void {
    document.getElementById('mergeTasksBtn')?.addEventListener('click', () => {
        const ids = Array.from(state.selectedTaskIds).sort((a, b) => a - b);
        if (ids.length < 2) return;
        
        const lang = state.currentLang || 'en';
        const modal = document.getElementById('mergeConfirmModal');
        const desc = document.getElementById('mergeConfirmDesc');
        if (!modal || !desc) return;

        // Find titles from current messages state
        const allMsgs = [...state.messages.inbox, ...state.messages.delegated, ...state.messages.reference];
        const getTitle = (id: number) => {
            const m = allMsgs.find(msg => msg.id === id);
            return m ? (m.task.length > 50 ? m.task.substring(0, 47) + '...' : m.task) : `#${id}`;
        };

        const destId = ids[0];
        const sourceIds = ids.slice(1);
        const destTitle = escapeHTML(getTitle(destId));
        const sourceTitles = sourceIds.map(id => `<strong>"${escapeHTML(getTitle(id))}"</strong>`).join(', ');

        const msgHtml = lang === 'ko'
            ? `${sourceTitles} 를 <br><span class="u-text-accent"><strong>"${destTitle}"</strong></span> (으)로 병합하시겠습니까?`
            : `${sourceTitles} will be merged into <br><span class="u-text-accent"><strong>"${destTitle}"</strong></span>. Proceed?`;

        desc.innerHTML = msgHtml;
        modal.classList.remove('hidden');
        // Why: the shared modal closer leaves an inline display:none that would keep it closed.
        modal.style.display = '';

        const confirmBtn = document.getElementById('confirmMergeBtn');
        const handleConfirm = async () => {
            if (confirmBtn) confirmBtn.onclick = null;
            modal.classList.add('hidden');
            
            try {
                await api.mergeTasks(sourceIds, destId);
                showToast(lang === 'ko' ? '병합 완료' : 'Merged successfully', 'success');
                clearTaskSelection();
                updateMergeBar();
                onMerged();
            } catch (e: unknown) {
                showToast(getErrorMessage(e) || 'Merge failed', 'error');
            }
        };
        // Why: assigning replaces the handler of a cancelled dialog, so only the latest selection merges.
        if (confirmBtn) confirmBtn.onclick = handleConfirm;
    });

    document.getElementById('clearSelectionBtn')?.addEventListener('click', () => {
        clearTaskSelection();
        updateMergeBar();
        // Use local render for speed instead of full fetch
        renderMessages(state.messages);
    });
}
