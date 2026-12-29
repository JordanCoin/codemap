using Shop.Domain.Orders;

namespace Shop.Infrastructure.Pricing;

internal sealed class LoyaltyDiscount : IDiscountPolicy
{
    public Money Apply(Order order, Money total) =>
        order.Customer.Points > 100 ? new(total.Amount * 0.95m) : total;
}
