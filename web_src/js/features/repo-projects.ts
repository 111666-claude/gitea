import {contrastColor} from '../utils/color.ts';
import {createSortable} from '../modules/sortable.ts';
import {GET, POST} from '../modules/fetch.ts';
import {performFetchActionRequest} from '../modules/fetch-action.ts';
import {hideModal} from '../modules/modal.ts';
import {queryElemChildren, queryElems, toggleElem} from '../utils/dom.ts';
import type {SortableEvent} from 'sortablejs';
import {toggleFullScreen} from '../utils.ts';
import {registerGlobalInitFunc} from '../modules/observer.ts';
import {localUserSettings} from '../modules/user-settings.ts';

function updateIssueCount(card: HTMLElement): void {
  const parent = card.parentElement!;
  const count = parent.querySelectorAll('.issue-card').length;
  parent.closest('.project-column')!.querySelector('.project-column-issue-count')!.textContent = String(count);
}

async function moveIssue({item, from, to, oldIndex}: SortableEvent): Promise<void> {
  updateIssueCount(from);
  updateIssueCount(to);

  const prevCard = item.previousElementSibling;
  const resp = await performFetchActionRequest(item, {
    method: 'POST',
    url: `${to.getAttribute('data-url')}/move`,
    data: {
      issueID: parseInt(item.getAttribute('data-issue')!),
      prevIssueID: prevCard ? parseInt(prevCard.getAttribute('data-issue')!) : 0,
    },
  });
  if (!resp && oldIndex !== undefined) {
    from.insertBefore(item, from.children[oldIndex]);
    return;
  }
  // an automatic column's position is decided by the server, so reload to show the real order
  if (to.closest('.project-column')?.getAttribute('data-automatic-sort') === 'true') {
    window.location.reload();
  }
}

function initRepoProjectSortable(): void {
  // the HTML layout is: #project-board.board > .project-column .cards > .issue-card
  const mainBoard = document.querySelector<HTMLElement>('#project-board')!;
  let boardColumns = mainBoard.querySelectorAll<HTMLElement>('.project-column');
  createSortable(mainBoard, {
    group: 'project-column',
    draggable: '.project-column',
    handle: '.project-column-header',
    delayOnTouchOnly: true,
    delay: 500,
    onSort: async () => {
      boardColumns = mainBoard.querySelectorAll<HTMLElement>('.project-column');

      const columnSorting = {
        columns: Array.from(boardColumns, (column, i) => ({
          columnID: parseInt(column.getAttribute('data-id')!),
          sorting: i,
        })),
      };

      try {
        await POST(mainBoard.getAttribute('data-url')!, {
          data: columnSorting,
        });
      } catch (error) {
        console.error(error);
      }
    },
  });

  for (const boardColumn of boardColumns) {
    const boardCardList = boardColumn.querySelector<HTMLElement>('.cards')!;
    const isAutomatic = boardColumn.getAttribute('data-automatic-sort') === 'true';
    createSortable(boardCardList, {
      group: 'shared',
      // cards can still leave an automatic column, but reordering inside it is rejected
      filter: isAutomatic ? '.issue-card' : undefined,
      onAdd: moveIssue,
      onUpdate: moveIssue,
      delayOnTouchOnly: true,
      delay: 500,
    });
  }
}

function initRepoProjectColumnLoadMore(): void {
  queryElems(document, '.project-column-load-more', (elButton) => {
    elButton.addEventListener('click', async () => {
      elButton.classList.add('is-loading');
      const page = parseInt(elButton.getAttribute('data-page')!) + 1;
      try {
        const baseURL = elButton.getAttribute('data-url')!;
        const resp = await GET(`${baseURL}${baseURL.includes('?') ? '&' : '?'}page=${page}`);
        if (!resp.ok) return;
        const data = await resp.json() as {html: string, has_more: boolean};
        elButton.insertAdjacentHTML('beforebegin', data.html);
        elButton.setAttribute('data-page', String(page));
        toggleElem(elButton, data.has_more);
        const boardColumn = elButton.closest('.project-column')!;
        const elCount = boardColumn.querySelector<HTMLElement>('.project-column-issue-count')!;
        elCount.textContent = String(boardColumn.querySelectorAll('.issue-card').length);
      } finally {
        elButton.classList.remove('is-loading');
      }
    });
  });
}

function initRepoProjectColumnEdit(writableProjectBoard: Element): void {
  const elModal = document.querySelector<HTMLDialogElement>('#project-column-modal-edit')!;
  const elForm = elModal.querySelector<HTMLFormElement>('form')!;

  const elColumnId = elForm.querySelector<HTMLInputElement>('input[name="id"]')!;
  const elColumnTitle = elForm.querySelector<HTMLInputElement>('input[name="title"]')!;
  const elColumnColor = elForm.querySelector<HTMLInputElement>('input[name="color"]')!;
  const elSortMode = elForm.querySelector<HTMLSelectElement>('select[name="sort_mode"]')!;
  const elAutoSortField = elForm.querySelector<HTMLSelectElement>('select[name="auto_sort_field"]')!;
  const elAutoSortDirection = elForm.querySelector<HTMLSelectElement>('select[name="auto_sort_direction"]')!;
  const elAutoSortFields = elForm.querySelector<HTMLElement>('.project-column-auto-sort-fields')!;

  const toggleAutoSortFields = (): void => {
    toggleElem(elAutoSortFields, elSortMode.value === '1');
  };
  elSortMode.addEventListener('change', toggleAutoSortFields);

  const attrDataColumnId = 'data-modal-project-column-id';
  const attrDataColumnTitle = 'data-modal-project-column-title-input';
  const attrDataColumnColor = 'data-modal-project-column-color-input';
  const attrDataSortMode = 'data-modal-project-column-sort-mode';
  const attrDataAutoSortField = 'data-modal-project-column-auto-sort-field';
  const attrDataAutoSortDirection = 'data-modal-project-column-auto-sort-direction';

  // the "new" button is not in project board, so need to query from document
  queryElems(document, '.show-project-column-modal-edit', (el) => {
    el.addEventListener('click', () => {
      elColumnId.value = el.getAttribute(attrDataColumnId)!;
      elColumnTitle.value = el.getAttribute(attrDataColumnTitle)!;
      elColumnColor.value = el.getAttribute(attrDataColumnColor)!;
      elColumnColor.dispatchEvent(new Event('input', {bubbles: true})); // trigger the color picker
      elSortMode.value = el.getAttribute(attrDataSortMode) === 'automatic' ? '1' : '0';
      elAutoSortField.value = {'updated': '1', 'closed': '2'}[el.getAttribute(attrDataAutoSortField)!] ?? '0';
      elAutoSortDirection.value = el.getAttribute(attrDataAutoSortDirection) === 'asc' ? '1' : '0';
      toggleAutoSortFields();
    });
  });

  elForm.addEventListener('submit', async (e) => {
    e.preventDefault();
    const columnId = elColumnId.value;
    const actionBaseLink = elForm.getAttribute('data-action-base-link');

    const formData = new FormData(elForm);
    const formLink = columnId ? `${actionBaseLink}/${columnId}` : `${actionBaseLink}/columns/new`;
    const formMethod = columnId ? 'PUT' : 'POST';

    try {
      elForm.classList.add('is-loading');
      const resp = await performFetchActionRequest(elForm, {url: formLink, method: formMethod, data: formData});
      if (!resp) return;
      if (!columnId) {
        window.location.reload(); // newly added column, need to reload the page
        return;
      }

      const elBoardColumn = writableProjectBoard.querySelector<HTMLElement>(`.project-column[data-id="${CSS.escape(columnId)}"]`)!;
      const wasAutomatic = elBoardColumn.getAttribute('data-automatic-sort') === 'true';
      // sort settings change which order is rendered, so a reload is the simplest consistent view
      if (wasAutomatic || elSortMode.value === '1') {
        window.location.reload();
        return;
      }

      // update the newly saved column title and color in the project board (to avoid reload)
      const elEditButton = writableProjectBoard.querySelector<HTMLButtonElement>(`.show-project-column-modal-edit[${CSS.escape(attrDataColumnId)}="${CSS.escape(columnId)}"]`)!;
      elEditButton.setAttribute(attrDataColumnTitle, elColumnTitle.value);
      elEditButton.setAttribute(attrDataColumnColor, elColumnColor.value);

      const elBoardColumnTitle = elBoardColumn.querySelector<HTMLElement>('.project-column-title-text')!;
      elBoardColumnTitle.textContent = elColumnTitle.value;
      if (elColumnColor.value) {
        const textColor = contrastColor(elColumnColor.value);
        elBoardColumn.style.setProperty('background', elColumnColor.value, 'important');
        elBoardColumn.style.setProperty('color', textColor, 'important');
        queryElemChildren(elBoardColumn, '.divider', (divider: HTMLElement) => divider.style.color = textColor);
      } else {
        elBoardColumn.style.removeProperty('background');
        elBoardColumn.style.removeProperty('color');
        queryElemChildren(elBoardColumn, '.divider', (divider: HTMLElement) => divider.style.removeProperty('color'));
      }

      hideModal(elModal);
    } finally {
      elForm.classList.remove('is-loading');
    }
  });
}

function initRepoProjectToggleFullScreen(elProjectsView: HTMLElement): void {
  const enterFullscreenBtn = document.querySelector('.screen-full');
  const exitFullscreenBtn = document.querySelector('.screen-normal');
  if (!enterFullscreenBtn || !exitFullscreenBtn) return;

  const settingKey = 'projects-view-options';
  type ProjectsViewOptions = {
    fullScreen: boolean;
  };
  const opts = localUserSettings.getJsonObject<ProjectsViewOptions>(settingKey, {fullScreen: false});
  const toggleFullscreenState = (isFullScreen: boolean) => {
    toggleFullScreen(elProjectsView, isFullScreen);
    toggleElem(enterFullscreenBtn, !isFullScreen);
    toggleElem(exitFullscreenBtn, isFullScreen);

    opts.fullScreen = isFullScreen;
    localUserSettings.setJsonObject(settingKey, opts);
  };

  enterFullscreenBtn.addEventListener('click', () => toggleFullscreenState(true));
  exitFullscreenBtn.addEventListener('click', () => toggleFullscreenState(false));
  if (opts.fullScreen) {
    // a temporary solution to remember the full screen state, not perfect,
    // just make UX better than before, especially for users who need to change the label filter frequently and want to keep full screen mode.
    toggleFullscreenState(true);
  }
}

export function initRepoProjectsView(): void {
  registerGlobalInitFunc('initRepoProjectsView', (elProjectsView) => {
    initRepoProjectToggleFullScreen(elProjectsView);
    initRepoProjectColumnLoadMore();

    const writableProjectBoard = document.querySelector('#project-board[data-project-board-writable="true"]');
    if (!writableProjectBoard) return;

    initRepoProjectSortable();
    initRepoProjectColumnEdit(writableProjectBoard);
  });
}
