import React, { FC, useState, useCallback } from 'react'
import Button from '@mui/material/Button'
import AddIcon from '@mui/icons-material/Add'
import Container from '@mui/material/Container'
import Alert from '@mui/material/Alert'

import Page from '../components/system/Page'
import OrgsTable from '../components/orgs/OrgsTable'
import EditOrgWindow from '../components/orgs/EditOrgWindow'
import DeleteConfirmWindow from '../components/widgets/DeleteConfirmWindow'

import useAccount from '../hooks/useAccount'

import {
  TypesOrganization,
} from '../api/api'

const Orgs: FC = () => {
  // Get account context to check admin status
  const account  = useAccount()
  const [editOrg, setEditOrg] = useState<TypesOrganization | undefined>()
  const [deleteOrg, setDeleteOrg] = useState<TypesOrganization | undefined>()
  const [editDialogOpen, setEditDialogOpen] = useState(false)
  const [deleteDialogOpen, setDeleteDialogOpen] = useState(false)

  const handleCreate = () => {
    setEditOrg(undefined)
    setEditDialogOpen(true)
  }

  const handleEdit = (org: TypesOrganization) => {
    setEditOrg(org)
    setEditDialogOpen(true)
  }

  const handleDelete = (org: TypesOrganization) => {
    setDeleteOrg(org)
    setDeleteDialogOpen(true)
  }

  const handleSubmit = async (org: TypesOrganization) => {
    if (org.id) {
      await account.organizationTools.updateOrganization(org.id, org)
      return
    }
    return await account.organizationTools.createOrganization(org)
  }

  const handleConfirmDelete = async () => {
    if (deleteOrg) {
      await account.organizationTools.deleteOrganization(deleteOrg.id!)
      setDeleteDialogOpen(false)
    }
  }

  if(!account.user) return null

  return (
    <Page
      breadcrumbTitle="Organizations"
      topbarContent={
        <Button
          variant="contained"
          color="secondary"
          startIcon={<AddIcon />}
          onClick={handleCreate}
        >
          Create Organization
        </Button>
      }
    >
      <Container maxWidth="lg" sx={{ mt: 4 }}>
        {account.organizationTools.listFailed ? (
          <Alert
            severity="error"
            action={
              <Button color="inherit" size="small" onClick={() => account.organizationTools.loadOrganizations()}>
                Retry
              </Button>
            }
          >
            Couldn't load your organizations.
          </Alert>
        ) : (
          <OrgsTable
            data={account.organizationTools.organizations}
            onEdit={handleEdit}
            onDelete={handleDelete}
            loading={!account.organizationTools.listLoaded}
          />
        )}
      </Container>

      <EditOrgWindow
        open={editDialogOpen}
        org={editOrg}
        onClose={() => setEditDialogOpen(false)}
        onSubmit={handleSubmit}
      />

      <DeleteConfirmWindow
        open={deleteDialogOpen}
        title={`organization "${deleteOrg?.display_name || deleteOrg?.name}"`}
        onCancel={() => setDeleteDialogOpen(false)}
        onSubmit={handleConfirmDelete}
      />
    </Page>
  )
}

export default Orgs
