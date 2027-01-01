namespace Shop.Domain.Orders;

public partial class Order
{
    public void Place() => Status = OrderStatus.Placed;
}
