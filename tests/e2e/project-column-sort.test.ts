import {env} from 'node:process';
import {test, expect} from '@playwright/test';
import {
  apiCreateIssue, apiCreateRepo, apiCreateProject, apiDeleteRepo, createProjectColumn, login, randomString,
} from './utils.ts';
import type {Page} from '@playwright/test';

const columnCards = (page: Page, column: string) => page.locator('.project-column', {hasText: column}).locator('.issue-card');

async function setColumnAutomaticSort(page: Page, column: string, direction: string): Promise<void> {
  const columnHeader = page.locator('.project-column', {hasText: column}).locator('.project-column-header');
  await columnHeader.locator('.ui.dropdown').click();
  await page.locator('.show-project-column-modal-edit', {hasText: 'Edit Column'}).first().click();
  const modal = page.locator('#project-column-modal-edit');
  await modal.locator('select[name="sort_mode"]').selectOption('1'); // automatic, creation time
  await modal.locator('select[name="auto_sort_direction"]').selectOption(direction);
  await modal.locator('.project-column-button-save').click();
  await expect(page.locator('.project-column', {hasText: column})).toHaveAttribute('data-automatic-sort', 'true');
}

test('automatic project column orders by timestamp with a stable order and reacts to new issues', async ({page}) => {
  const repoName = `e2e-column-sort-${randomString(8)}`;
  const user = env.GITEA_TEST_E2E_USER!;
  await login(page);
  await apiCreateRepo(page.request, {name: repoName, autoInit: false});
  const projectID = await apiCreateProject(page.request, user, repoName, 'Sort Board');
  await createProjectColumn(page.request, user, repoName, projectID, 'Backlog');

  const titles = ['Equal A', 'Equal B', 'Equal C'];
  for (const title of titles) {
    await apiCreateIssue(page.request, {owner: user, repo: repoName, title, projects: [projectID]});
  }

  try {
    await page.goto(`/${user}/${repoName}/projects/${projectID}`);
    await expect(columnCards(page, 'Backlog')).toHaveCount(3);

    await setColumnAutomaticSort(page, 'Backlog', '0'); // creation time, newest first
    const backlog = page.locator('.project-column', {hasText: 'Backlog'});
    await expect(backlog.locator('.project-column-sort-badge')).toBeVisible();

    // the latest created issue leads, and the order is deterministic
    await expect(columnCards(page, 'Backlog').first()).toContainText('Equal C');

    // oldest-first flips the whole column while keeping every card
    await setColumnAutomaticSort(page, 'Backlog', '1');
    await expect(columnCards(page, 'Backlog').first()).toContainText('Equal A');
    await expect(columnCards(page, 'Backlog')).toHaveCount(3);

    // a newly created issue takes the top spot in newest-first order after reloading the board
    await setColumnAutomaticSort(page, 'Backlog', '0');
    await apiCreateIssue(page.request, {owner: user, repo: repoName, title: 'Newest arrival', projects: [projectID]});
    await page.reload();
    await expect(columnCards(page, 'Backlog').first()).toContainText('Newest arrival');
  } finally {
    await apiDeleteRepo(page.request, user, repoName);
  }
});
