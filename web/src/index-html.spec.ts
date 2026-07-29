import { readFileSync } from 'node:fs'
import { expect, it } from 'vitest'

it('declares the mobile viewport in the entry HTML', () => {
  const html = readFileSync('index.html', 'utf8')

  expect(html).toContain('<meta name="viewport" content="width=device-width, initial-scale=1">')
})
