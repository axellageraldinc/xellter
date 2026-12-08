import { Badge } from '@/components/ui/badge'

/**
 * BillingBadge marks free ($0 / local) models with a subtle green badge.
 * Paid models carry no billing badge (their USD price is shown directly).
 */
export function BillingBadge({
  billing,
  className,
  title,
}: {
  billing: string | undefined
  className?: string
  title?: string
}) {
  if (!billing || billing.toLowerCase() !== 'free') return null
  return (
    <Badge tone="success" className={className} title={title}>
      free
    </Badge>
  )
}
