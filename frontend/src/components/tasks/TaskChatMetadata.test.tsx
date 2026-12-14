import { fireEvent, render, screen, within } from '@testing-library/react'
import { createTheme, ThemeProvider } from '@mui/material/styles'
import { describe, expect, it, vi } from 'vitest'

import TaskChatMetadata from './TaskChatMetadata'

vi.mock('../../hooks/useSnackbar', () => ({ default: () => ({ success: vi.fn(), error: vi.fn() }) }))

const renderMetadata = (onOpenProject = vi.fn()) => {
  render(
    <ThemeProvider theme={createTheme({ palette: { mode: 'dark' } })}>
      <TaskChatMetadata
        projectName="Software Developer @ unmanned-org"
        onOpenProject={onOpenProject}
        primaryRepository={{
          id: 'repo-1',
          name: 'keel',
          external_url: 'https://github.com/keel-hq/keel.git',
        }}
        branchName="feature/project-chat-sidebar"
        pullRequests={[
          {
            repository_id: 'repo-1',
            repository_name: 'keel',
            pr_number: 2948,
            pr_state: 'open',
            pr_url: 'https://github.com/keel-hq/keel/pull/2948',
          },
          {
            repository_id: 'repo-2',
            repository_name: 'secondary-repo',
            pr_number: 41,
            pr_state: 'open',
            pr_url: 'https://github.com/example/secondary-repo/pull/41',
          },
          {
            repository_id: 'repo-2',
            repository_name: 'closed-repo',
            pr_number: 22,
            pr_state: 'closed',
            pr_url: 'https://github.com/example/closed-repo/pull/22',
          },
        ]}
      />
    </ThemeProvider>,
  )
  return onOpenProject
}

describe('TaskChatMetadata', () => {
  it('collapses project, repository and branch context into one menu button', () => {
    renderMetadata()

    const trigger = screen.getByRole('button', {
      name: 'Task context: Software Developer @ unmanned-org · keel · feature/project-chat-sidebar',
    })
    expect(screen.queryByText('feature/project-chat-sidebar')).not.toBeInTheDocument()
    fireEvent.click(trigger)
    expect(screen.getByRole('menu', { name: 'Task context' })).toBeInTheDocument()
  })

  it('links project, primary repository, and open pull request context', () => {
    const onOpenProject = renderMetadata()
    fireEvent.click(screen.getByRole('button', { name: /^Task context:/ }))

    const projectItem = screen.getByRole('menuitem', {
      name: 'Open Software Developer @ unmanned-org specs',
    })
    expect(projectItem.querySelector('.lucide-kanban')).toBeInTheDocument()
    fireEvent.click(projectItem)
    expect(onOpenProject).toHaveBeenCalledOnce()

    fireEvent.click(screen.getByRole('button', { name: /^Task context:/ }))
    expect(screen.getByRole('menuitem', {
      name: 'Primary repository · https://github.com/keel-hq/keel.git',
    })).toHaveAttribute('href', 'https://github.com/keel-hq/keel.git')
    expect(screen.getByRole('menuitem', { name: 'Open pull request #2948 · keel' })).toHaveAttribute(
      'href',
      'https://github.com/keel-hq/keel/pull/2948',
    )
    expect(screen.queryByText('#41')).not.toBeInTheDocument()
    expect(screen.queryByText('#22')).not.toBeInTheDocument()
  })

  it('shows the working branch with the branching icon', () => {
    renderMetadata()
    fireEvent.click(screen.getByRole('button', { name: /^Task context:/ }))

    const branch = screen.getByRole('menuitem', { name: 'Copy working branch feature/project-chat-sidebar' })
    expect(within(branch).getByText('feature/project-chat-sidebar')).toBeInTheDocument()
    expect(branch.querySelector('.lucide-git-branch')).toBeInTheDocument()
  })
})
