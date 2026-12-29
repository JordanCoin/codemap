using Shop.Domain.Events;

namespace Shop.App;

// Depends only on interfaces; DI picks the implementations.
public sealed class CheckoutService(
    IOrderRepository repository,
    IEnumerable<IDiscountPolicy> discounts,
    IEventHandler<OrderPlaced> placed)
{
    public void Checkout(Order order)
    {
        var total = discounts.Aggregate(order.Total(), (sum, d) => d.Apply(order, sum));
        order.Place();
        repository.Save(order);
        placed.Handle(new(order.Id, Round(total)));
    }
}
