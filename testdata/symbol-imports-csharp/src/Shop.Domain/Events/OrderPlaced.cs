namespace Shop.Domain.Events;

public sealed record OrderPlaced(Guid OrderId, Money Total);
