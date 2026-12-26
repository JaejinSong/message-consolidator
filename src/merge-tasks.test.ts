// @vitest-environment happy-dom
import { describe, it, expect, vi, beforeAll } from 'vitest';
import { api } from './api';
import { modals } from './modals';
import { initMergeControls } from './renderers/merge-tasks';
import { setTaskSelection, clearTaskSelection } from './state';

vi.mock('./api', () => ({ api: { mergeTasks: vi.fn().mockResolvedValue(undefined) } }));

const select = (...ids: number[]) => {
    clearTaskSelection();
    ids.forEach(id => setTaskSelection(id, true));
};
const click = (selector: string) => document.querySelector<HTMLElement>(selector)!.click();

describe('merge confirmation', () => {
    beforeAll(() => {
        document.body.innerHTML = `
            <button id="mergeTasksBtn"></button>
            <div id="mergeConfirmModal" class="c-modal hidden">
                <div id="mergeConfirmDesc"></div>
                <button id="confirmMergeBtn"></button>
                <button id="cancelBtn" data-action="close-modal"></button>
            </div>`;
        modals.attachGlobalCloseListeners();
        initMergeControls(() => {});
    });

    it('reopens after a cancel and merges only the latest selection', async () => {
        const modal = document.getElementById('mergeConfirmModal')!;

        select(1, 2);
        click('#mergeTasksBtn');
        click('#cancelBtn');

        select(3, 4);
        click('#mergeTasksBtn');
        expect(modal.classList.contains('hidden')).toBe(false);
        expect(modal.style.display).not.toBe('none');

        click('#confirmMergeBtn');
        await vi.waitFor(() => expect(api.mergeTasks).toHaveBeenCalled());
        expect(vi.mocked(api.mergeTasks).mock.calls).toEqual([[[4], 3]]);
    });
});
