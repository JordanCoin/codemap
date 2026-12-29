using Shop.Domain.Orders;

namespace Shop.Infrastructure.Pricing;

internal sealed class SeasonalDiscount : IDiscountPolicy
{
    public Money Apply(Order order, Money total) => new(total.Amount - 1m);
}
