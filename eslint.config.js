import tseslint from 'typescript-eslint';

export default tseslint.config(
  {
    ignores: [
      '**/dist/**', '**/node_modules/**', '**/generated/**', 'clients/**', 'engines/**',
      '**/*.d.ts', 'internal/**', 'web/test-results/**', 'web/playwright-report/**', '.work-*/**', 'protocol/fixtures/bundles/**',
    ],
  },
  ...tseslint.configs.recommended,
  {
    rules: {
      '@typescript-eslint/no-explicit-any': 'error',
      '@typescript-eslint/no-unused-vars': ['error', { argsIgnorePattern: '^_', varsIgnorePattern: '^_' }],
    },
  },
);
