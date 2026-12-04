import { afterEach, describe, expect, it } from 'vitest';
import { cleanup, render, screen } from '@testing-library/react';
import { SidebarNav, activeNavPath } from './App';
import { navigation } from './router';

afterEach(cleanup);

function markedItems() {
  return screen
    .getAllByRole('link')
    .filter((link) => link.getAttribute('aria-current') === 'page')
    .map((link) => link.textContent ?? '');
}

function labelFor(path: string): string {
  const entry = navigation.find(([, item]) => item === path);
  expect(entry, `unknown nav path ${path}`).toBeTruthy();
  return entry?.[0] ?? '';
}

describe('sidebar active state', () => {
  it('marks exactly one nav item for every route the console serves', () => {
    const routes = [
      '/',
      ...navigation.map(([, path]) => path),
      '/apps/a1',
      '/apps/a1/edit',
      '/devices/pair',
      '/preview/sess-1',
    ];
    for (const route of routes) {
      cleanup();
      render(<SidebarNav route={route} />);
      expect(markedItems()).toHaveLength(1);
      expect(markedItems()[0]).toBe(labelFor(activeNavPath(route) ?? ''));
    }
  });

  it('attributes preview routes to Apps instead of the previous page', () => {
    render(<SidebarNav route="/preview/sess-1" />);
    expect(markedItems()).toEqual(['Apps']);
    const settings = screen.getByRole('link', { name: 'Settings' });
    expect(settings.getAttribute('aria-current')).toBeNull();
    expect(settings.className).toBe('');
    expect(screen.getByRole('link', { name: 'Apps' }).className).toBe('active');
  });

  it('maps routes to nav paths', () => {
    expect(activeNavPath('/')).toBe('/');
    expect(activeNavPath('/logs')).toBe('/logs');
    expect(activeNavPath('/devices/pair')).toBe('/devices');
    expect(activeNavPath('/apps/a1/edit')).toBe('/apps');
    expect(activeNavPath('/preview/sess-1')).toBe('/apps');
    expect(activeNavPath('/nowhere')).toBeUndefined();
  });

  it('leaves nothing marked on an unknown route', () => {
    render(<SidebarNav route="/nowhere" />);
    expect(markedItems()).toEqual([]);
  });
});
