import { defineConfig } from 'vitest/config';
import react from '@vitejs/plugin-react';

export default defineConfig({
  resolve: { tsconfigPaths: true },
  plugins: [react()],
  test: {
    environment: 'jsdom',
    include: ['src/**/*.test.{ts,tsx}'],
    reporters: process.env.CI ? ['default', 'junit'] : ['default'],
    outputFile: { junit: './test-results/unit-junit.xml' },
    coverage: {
      provider: 'v8',
      reportsDirectory: './coverage/unit',
      reporter: ['text', 'html', 'lcov', 'json-summary'],
      include: ['src/**/*.{ts,tsx}'],
      exclude: [
        '**/*.d.ts',
        '**/*.test.{ts,tsx}',
        '**/routeTree.gen.ts',
        'src/shared/test/**',
        'src/test/**',
      ],
      thresholds: {
        lines: 49,
        functions: 35,
        statements: 46,
        branches: 31,
        // Core logic is cheap to test and shared by everything: hold it to a higher bar.
        'src/shared/{api,utils}/**': { lines: 90, functions: 90, statements: 90, branches: 80 },
        'src/features/**': { lines: 55, functions: 40, statements: 52, branches: 38 },
      },
    },
  },
});
