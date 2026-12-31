namespace Shop.Domain.Orders;

public partial class Order
{
    public Money Total() => _lines.Aggregate(Money.Zero, (sum, line) => sum + line.Price);
}
