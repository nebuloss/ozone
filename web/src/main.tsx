import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import App from './app'
import { SnackProvider } from './kit'
import './styles.css'

const root = document.getElementById('root')
if (root === null) throw new Error('ozone: #root is missing from index.html')

createRoot(root).render(
  <StrictMode>
    <SnackProvider>
      <App />
    </SnackProvider>
  </StrictMode>,
)
