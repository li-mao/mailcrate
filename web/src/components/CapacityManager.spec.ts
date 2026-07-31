import { render, screen } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import CapacityManager from './CapacityManager.vue'
import { formalBatch, jsonResponse } from '../test/fixtures'

describe('CapacityManager', () => {
  it('previews and redeems mailbox capacity with parsed codes', async () => {
    const user = userEvent.setup()
    const updatedBatch = {
      ...formalBatch,
      mailboxes: [...formalBatch.mailboxes, { id: 'mailbox-added', address: 'added@mail.test', password: 'added-password' }],
      capacity: { mailbox_units: 1, max_mailbox_units: 99 },
    }
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse({ batch: updatedBatch }))
    vi.stubGlobal('fetch', fetchMock)
    const { emitted } = render(CapacityManager, { props: { batch: formalBatch } })

    await user.type(screen.getByLabelText('邮箱兑换码'), 'A\nB')
    expect(screen.getByText('需要 2 个兑换码，价格 USD 1.00')).toBeVisible()
    await user.click(screen.getByRole('button', { name: '兑换邮箱容量' }))

    expect(fetchMock).toHaveBeenCalledWith('/api/v1/capacity-redemptions', expect.objectContaining({
      method: 'POST',
      body: JSON.stringify({ purpose: 'mailbox', codes: ['A', 'B'] }),
    }))
    expect(emitted('updated')).toEqual([[updatedBatch]])
  })

  it('previews and redeems sending capacity for the requested dates and layers', async () => {
    const user = userEvent.setup()
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse({ batch: formalBatch }))
    vi.stubGlobal('fetch', fetchMock)
    render(CapacityManager, { props: { batch: formalBatch } })

    await user.type(screen.getByLabelText('发信兑换码'), 'A\nB')
    await user.clear(screen.getByLabelText('连续天数'))
    await user.type(screen.getByLabelText('连续天数'), '2')
    expect(screen.getByText('需要 2 个兑换码，价格 USD 1.00')).toBeVisible()
    await user.click(screen.getByRole('button', { name: '兑换发信容量' }))

    expect(fetchMock).toHaveBeenCalledWith('/api/v1/capacity-redemptions', expect.objectContaining({
      method: 'POST',
      body: JSON.stringify({
        purpose: 'sending', codes: ['A', 'B'], start_date: '2026-07-31', day_count: 2, layer_count: 1,
      }),
    }))
  })
})
