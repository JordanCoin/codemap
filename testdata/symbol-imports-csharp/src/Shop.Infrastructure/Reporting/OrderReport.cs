using DomainOrder = Shop.Domain.Orders.Order;

namespace Shop.Infrastructure.Reporting;

public static class OrderReport
{
    // "Order" here is the report row next door, not the domain class.
    public static Order From(DomainOrder source) => new(source.Id, source.Total().Format());
}
