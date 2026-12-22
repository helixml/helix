import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'

import APIKeysSection from './APIKeysSection'
import { IApiKey } from '../../types'

const key: IApiKey = {
  id: 'key_0123456789abcdef01234567',
  owner: 'user-1',
  owner_type: 'user',
  key: 'hl-aaaa',
  key_prefix: 'hl-aaaa',
  name: 'app key',
  app_id: 'app_1',
  type: 'app',
}

describe('APIKeysSection', () => {
  it('shows the stored prefix rather than a masked hash and deletes by key id', () => {
    const onDeleteKey = vi.fn()
    render(
      <APIKeysSection
        apiKeys={[key]}
        onAddAPIKey={vi.fn()}
        onDeleteKey={onDeleteKey}
        allowedDomains={[]}
        setAllowedDomains={vi.fn()}
        isReadOnly={false}
      />,
    )

    expect(screen.getByText('hl-aaaa...')).toBeInTheDocument()
    expect(screen.queryByText(/sha256:/)).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: /delete api key/i }))
    expect(onDeleteKey).toHaveBeenCalledWith('key_0123456789abcdef01234567')
  })

  it('falls back to the key value when a legacy key has no id', () => {
    const onDeleteKey = vi.fn()
    render(
      <APIKeysSection
        apiKeys={[{ ...key, id: undefined, key_prefix: undefined, key: 'hl-legacy' }]}
        onAddAPIKey={vi.fn()}
        onDeleteKey={onDeleteKey}
        allowedDomains={[]}
        setAllowedDomains={vi.fn()}
        isReadOnly={false}
      />,
    )

    expect(screen.getByText('hl-legacy...')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /delete api key/i }))
    expect(onDeleteKey).toHaveBeenCalledWith('hl-legacy')
  })
})
