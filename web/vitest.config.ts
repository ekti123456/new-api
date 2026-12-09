/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { globSync, readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

import { defineConfig } from 'vitest/config'

const root = path.dirname(fileURLToPath(import.meta.url))

export default defineConfig({
  resolve: { alias: { '@': path.resolve(root, './src') } },
  test: {
    environment: 'jsdom',
    server: { deps: { inline: [/@lobehub\//, /antd-style/] } },
    setupFiles: ['./src/test-setup.ts'],
    clearMocks: true,
    restoreMocks: true,
    // The fork also has node:test suites. Run each file with the runner
    // whose assertions and lifecycle hooks it imports.
    include: globSync('src/**/*.test.{ts,tsx}', { cwd: root }).filter((file) =>
      /from\s+['"]vitest['"]/.test(readFileSync(path.join(root, file), 'utf8'))
    ),
  },
})
