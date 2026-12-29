namespace Shop.Domain.Abstractions;

public interface IOrderRepository
{
    void Save(Order order);
}
