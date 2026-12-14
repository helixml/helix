import { useEffect, useRef, useState } from 'react'

export default function useElementVisibility<T extends Element>() {
  const elementRef = useRef<T>(null)
  const [isVisible, setIsVisible] = useState(false)

  useEffect(() => {
    if (!elementRef.current) return

    const observer = new IntersectionObserver(([entry]) => {
      setIsVisible(entry.isIntersecting)
    })
    observer.observe(elementRef.current)
    return () => observer.disconnect()
  }, [])

  return { elementRef, isVisible }
}
