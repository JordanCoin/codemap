using Shop.Domain.Events;

namespace Shop.Infrastructure.Messaging;

internal sealed class EmailOnOrderPlaced : IEventHandler<OrderPlaced>
{
    public void Handle(OrderPlaced e) => Console.WriteLine($"Order {e.OrderId}: {e.Total.Format()}");
}
