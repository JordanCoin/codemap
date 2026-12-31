using Shop.Domain.Orders;

namespace Shop.Infrastructure.Persistence;

// IOrderRepository is visible only through the <Using> item in the csproj.
internal sealed class InMemoryOrderRepository : IOrderRepository
{
    private readonly Dictionary<Guid, Order> _orders = [];

    public void Save(Order order) => _orders[order.Id] = order;
}
