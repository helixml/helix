import { FC } from 'react'
import Alert from '@mui/material/Alert'
import Button from '@mui/material/Button'

// A read that failed with nothing to show: say so and offer a retry, rather
// than leaving a spinner or an empty page.
const LoadErrorAlert: FC<{ message: string, onRetry: () => void }> = ({ message, onRetry }) => (
  <Alert
    severity="error"
    action={
      <Button color="inherit" size="small" onClick={onRetry}>
        Retry
      </Button>
    }
  >
    {message}
  </Alert>
)

export default LoadErrorAlert
