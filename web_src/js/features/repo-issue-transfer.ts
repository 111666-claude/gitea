import {GET, POST} from '../modules/fetch.ts';
import {showModal, hideModal} from '../modules/modal.ts';
import {showErrorToast, showSuccessToast} from '../modules/toast.ts';
import {errorMessage} from '../modules/errors.ts';
import {html} from '../utils/html.ts';
import {toggleElem} from '../utils/dom.ts';

type LabelTransfer = {id: number, name: string, target_id: number, conflict: boolean};
type IssuePreview = {
  issue_id: number, index: number, title: string, content_version: number,
  updated_unix: number, target_index: number, labels: LabelTransfer[], error_code?: string, transferable: boolean,
};
type PreviewResponse = {issues: IssuePreview[], all_transferable: boolean};
type RepoItem = {id: number, full_name: string};

const errorCodeLocale: Record<string, string> = {
  source_permission: 'permission-conflict',
  target_permission: 'permission-conflict',
  version_conflict: 'version-conflict',
  wrong_source_repo: 'permission-conflict',
  pull_request: 'permission-conflict',
};

async function searchRepositories(url: string, query: string): Promise<RepoItem[]> {
  const resp = await GET(`${url}${url.includes('?') ? '&' : '?'}q=${encodeURIComponent(query)}&limit=10`);
  if (!resp.ok) throw new Error(`http: ${resp.status}`);
  const body = await resp.json();
  return (body.data ?? []).map((item: {repository: RepoItem}) => item.repository);
}

function attachRepoPicker(container: HTMLElement, onSelect: (repo: RepoItem | null) => void): void {
  const input = container.querySelector<HTMLInputElement>('input.prompt')!;
  const results = container.querySelector<HTMLElement>('.results')!;
  const searchUrl = container.closest('.modal-dialog')!.getAttribute('data-repo-search-url')!;
  let timer: number | undefined;

  const render = (repos: RepoItem[]) => {
    results.replaceChildren(...repos.map((repo) => {
      const item = document.createElement('div');
      item.className = 'result';
      item.textContent = repo.full_name;
      item.addEventListener('mousedown', (e) => {
        e.preventDefault();
        input.value = repo.full_name;
        results.style.display = 'none';
        onSelect(repo);
      });
      return item;
    }));
    results.style.display = repos.length ? 'block' : 'none';
  };

  input.addEventListener('input', () => {
    onSelect(null);
    window.clearTimeout(timer);
    const query = input.value.trim();
    if (query.length < 2) {
      results.style.display = 'none';
      return;
    }
    timer = window.setTimeout(async () => {
      try {
        render(await searchRepositories(searchUrl, query));
      } catch (err) {
        showErrorToast(errorMessage(err));
      }
    }, 250);
  });
}

function initRepoSearch(modal: HTMLDialogElement): {getRepo: () => RepoItem | null} {
  const search = modal.querySelector<HTMLElement>('#issue-transfer-repo-search')!;
  let selected: RepoItem | null = null;
  attachRepoPicker(search, (repo) => {
    selected = repo;
    modal.querySelector<HTMLButtonElement>('#issue-transfer-preview-btn')!.disabled = repo === null;
  });
  return {getRepo: () => selected};
}

function selectedIssueIDs(): string[] {
  return Array.from(document.querySelectorAll<HTMLInputElement>('.issue-checkbox:checked'),
    (el) => el.getAttribute('data-issue-id')!);
}

async function responseErrorMessage(resp: Response): Promise<string> {
  try {
    const body = await resp.json();
    if (body?.errorMessage) return body.errorMessage;
  } catch {
    // fall through to the generic message when the response is not JSON
  }
  return `http: ${resp.status} ${resp.statusText}`;
}

function renderPreview(modal: HTMLDialogElement, preview: PreviewResponse) {
  const tbody = modal.querySelector('tbody')!;
  const conflicts = modal.querySelector<HTMLElement>('#issue-transfer-conflicts')!;
  const conflictLines: string[] = [];

  tbody.replaceChildren(...preview.issues.map((item) => {
    const row = document.createElement('tr');
    const labels = item.labels.map((label) => {
      return label.conflict
        ? html`<span class="ui label tw-line-through">${label.name}</span>`
        : html`<span class="ui label">${label.name}</span>`;
    }).join(' ');
    let conflictText = '';
    if (item.error_code) {
      const key = errorCodeLocale[item.error_code] ?? 'permission-conflict';
      conflictText = modal.getAttribute(`data-${key}`)!;
      conflictLines.push(`#${item.index}: ${conflictText}`);
    }
    row.innerHTML = html`
      <td>#${item.index}</td>
      <td>#${item.target_index}</td>
      <td>${labels}</td>
      <td class="tw-text-red">${conflictText}</td>`;
    return row;
  }));

  toggleElem(conflicts, conflictLines.length > 0);
  conflicts.textContent = conflictLines.length
    ? `${modal.getAttribute('data-not-transferable')!}\n${conflictLines.join('\n')}`
    : '';
  modal.querySelector<HTMLButtonElement>('#issue-transfer-confirm-btn')!.disabled = !preview.all_transferable;
  toggleElem(modal.querySelector('#issue-transfer-preview')!, true);
}

export function initIssueTransfer() {
  initBatchTransfer();
  initSingleTransfer();
}

function initSingleTransfer() {
  const modal = document.querySelector<HTMLDialogElement>('#sidebar-transfer-issue');
  if (!modal) return;

  const search = modal.querySelector<HTMLElement>('#single-issue-transfer-repo-search')!;
  const repoIDInput = modal.querySelector<HTMLInputElement>('#single-issue-transfer-repo-id')!;
  const submit = modal.querySelector<HTMLButtonElement>('#single-issue-transfer-submit')!;
  const form = modal.querySelector<HTMLFormElement>('#single-issue-transfer-form')!;
  attachRepoPicker(search, (repo) => {
    repoIDInput.value = repo ? String(repo.id) : '';
    submit.disabled = repo === null;
  });

  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    if (!repoIDInput.value) return;
    submit.classList.add('is-loading');
    try {
      const resp = await POST(modal.getAttribute('data-transfer-url')!, {
        data: new URLSearchParams({target_repo_id: repoIDInput.value}),
      });
      if (!resp.ok) {
        showErrorToast(await responseErrorMessage(resp));
        return;
      }
      const body = await resp.json();
      showSuccessToast(modal.getAttribute('data-success')!);
      window.location.assign(body.target_url);
    } catch (err) {
      showErrorToast(errorMessage(err));
    } finally {
      submit.classList.remove('is-loading');
    }
  });
}

function initBatchTransfer() {
  const openButton = document.querySelector<HTMLButtonElement>('#issue-transfer-button');
  const modal = document.querySelector<HTMLDialogElement>('#issue-transfer-modal');
  if (!openButton || !modal) return;

  const {getRepo} = initRepoSearch(modal);
  let lastPreview: PreviewResponse | null = null;

  openButton.addEventListener('click', (e) => {
    e.preventDefault();
    const ids = selectedIssueIDs();
    if (!ids.length) {
      showErrorToast(modal.getAttribute('data-empty')!);
      return;
    }
    lastPreview = null;
    modal.querySelector<HTMLButtonElement>('#issue-transfer-confirm-btn')!.disabled = true;
    toggleElem(modal.querySelector('#issue-transfer-preview')!, false);
    showModal(modal);
  });

  modal.querySelector<HTMLButtonElement>('#issue-transfer-preview-btn')!.addEventListener('click', async () => {
    const repo = getRepo();
    if (!repo) return;
    const ids = selectedIssueIDs();
    try {
      const resp = await POST(modal.getAttribute('data-preview-url')!, {
        data: new URLSearchParams({target_repo_id: String(repo.id), issue_ids: ids.join(',')}),
      });
      if (!resp.ok) {
        showErrorToast(await responseErrorMessage(resp));
        return;
      }
      const preview: PreviewResponse = await resp.json();
      lastPreview = preview;
      renderPreview(modal, preview);
    } catch (err) {
      showErrorToast(errorMessage(err));
    }
  });

  modal.querySelector<HTMLButtonElement>('#issue-transfer-confirm-btn')!.addEventListener('click', async () => {
    const repo = getRepo();
    if (!repo || !lastPreview) return;
    const ids = selectedIssueIDs();
    const versions = lastPreview.issues.map((item) => item.content_version).join(',');
    const updatedUnix = lastPreview.issues.map((item) => item.updated_unix).join(',');
    const button = modal.querySelector<HTMLButtonElement>('#issue-transfer-confirm-btn')!;
    button.classList.add('is-loading');
    try {
      const resp = await POST(modal.getAttribute('data-confirm-url')!, {
        data: new URLSearchParams({
          target_repo_id: String(repo.id),
          issue_ids: ids.join(','),
          content_versions: versions,
          updated_unix: updatedUnix,
        }),
      });
      if (!resp.ok) {
        showErrorToast(await responseErrorMessage(resp));
        return;
      }
      const body = await resp.json();
      hideModal(modal);
      showSuccessToast(modal.getAttribute('data-success')!);
      window.location.assign(body.transferred[0].target_url);
    } catch (err) {
      showErrorToast(errorMessage(err));
    } finally {
      button.classList.remove('is-loading');
    }
  });
}
