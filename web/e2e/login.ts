import { expect, test } from '@playwright/test';
import { password } from '../playwright.config';

test('log in', async ({ page }) => {
  await page.goto('/p/1/settings');
  await page.getByLabel('Password').fill('not the password');
  await page.getByRole('button', { name: 'Log in' }).click();
  await expect(page.getByRole('alert')).toBeVisible();
  await page.getByLabel('Password').fill(password);
  await page.keyboard.press('Enter');
  await expect(page.getByRole('heading', { name: 'Settings' })).toBeVisible(); // the page that was asked for
  await page.context().storageState({ path: 'test-results/session.json' });
});
