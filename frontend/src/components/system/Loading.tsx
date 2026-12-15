import { FC } from 'react'

import PageLoader from '../widgets/PageLoader'

const Loading: FC<{ message?: string }> = ({ message }) => <PageLoader fill message={message} />

export default Loading
