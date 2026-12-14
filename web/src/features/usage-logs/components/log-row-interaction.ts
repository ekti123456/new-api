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
import type { KeyboardEvent, MouseEvent } from 'react'

const interactive =
  'button, a, input, select, textarea, summary, [role="button"], [role="link"], [role="menuitem"], [contenteditable], [data-slot="popover-trigger"], [data-tool-surcharge-indicator], .cursor-copy, .cursor-help'

// Inline controls keep their normal action. Portaled menus can bubble a React
// click through a row even though the target is outside its DOM subtree.
export function logRowInteraction(
  open: (() => void) | undefined,
  title: string
) {
  if (!open) return {}
  return {
    tabIndex: 0,
    title,
    'aria-haspopup': 'dialog' as const,
    onClick(event: MouseEvent<HTMLElement>) {
      if (
        event.defaultPrevented ||
        event.button !== 0 ||
        event.shiftKey ||
        event.ctrlKey ||
        event.metaKey ||
        event.altKey
      ) {
        return
      }
      const target = event.target
      if (
        !(target instanceof Element) ||
        !event.currentTarget.contains(target) ||
        target.closest(interactive)
      ) {
        return
      }
      if (window.getSelection()?.toString().trim()) return
      event.currentTarget.focus({ preventScroll: true })
      open()
    },
    onKeyDown(event: KeyboardEvent<HTMLElement>) {
      if (
        event.defaultPrevented ||
        event.target !== event.currentTarget ||
        event.repeat ||
        event.ctrlKey ||
        event.altKey ||
        event.metaKey ||
        event.shiftKey
      ) {
        return
      }
      if (event.key !== 'Enter' && event.key !== ' ') return
      event.preventDefault()
      open()
    },
  }
}
